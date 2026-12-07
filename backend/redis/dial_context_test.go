package redis

import (
	"context"
	"errors"
	"net"
	"syscall"
	"testing"
	"time"

	miniredisserver "github.com/alicebob/miniredis/v2/server"
	"github.com/gomodule/redigo/redis"
)

func TestContextDialWaitsForCallerCancellationAndPoolRecovers(t *testing.T) {
	server := newRedisTestServer(t)
	server.RequireAuth("secret")
	started := make(chan struct{}, 1)
	server.Server().SetPreHook(func(_ *miniredisserver.Peer, command string, _ ...string) bool {
		if command == "AUTH" {
			select {
			case started <- struct{}{}:
			default:
			}
			return true // Keep initialization blocked until the caller is cancelled.
		}
		return false
	})
	pool := &redis.Pool{MaxIdle: 1, DialContext: newRedisDialer("redis://:secret@"+server.Addr()+"/1", time.Second)}
	t.Cleanup(func() { pool.Close() })

	// A context timer can run after the socket deadline has already elapsed.
	// Hold that interval open until AUTH starts so the regression is deterministic.
	ctx := delayedRedisDeadlineContext{
		Context:  context.Background(),
		deadline: time.Now().Add(-time.Second),
		done:     make(chan struct{}),
	}
	defer func() {
		select {
		case <-ctx.done:
		default:
			close(ctx.done)
		}
	}()
	result := make(chan error, 1)
	go func() {
		conn, err := getRedisConnectionContext(ctx, pool)
		if conn != nil {
			conn.Close()
		}
		result <- err
	}()
	select {
	case <-started:
	case err := <-result:
		t.Fatalf("dial returned before caller cancellation reached AUTH: %T %v", err, err)
	case <-time.After(2 * time.Second):
		t.Fatal("Redis initialization did not start")
	}
	close(ctx.done)
	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("caller deadline = %T %v; want context.DeadlineExceeded", err, err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("caller cancellation did not interrupt initialization")
	}

	server.Server().SetPreHook(nil)
	conn, err := getRedisConnectionContext(context.Background(), pool)
	if err != nil {
		t.Fatalf("same pool did not recover after dial cancellation: %v", err)
	}
	defer conn.Close()
	if _, err := conn.Do("SET", "after-dial-cancellation", "value"); err != nil {
		t.Fatalf("recovered connection did not authenticate: %v", err)
	}
	if !server.DB(1).Exists("after-dial-cancellation") || server.DB(0).Exists("after-dial-cancellation") {
		t.Fatal("recovered connection did not select database 1")
	}
}

// delayedRedisDeadlineContext models an elapsed deadline whose context timer has
// not run yet. Closing done delivers the caller's pending deadline cancellation.
type delayedRedisDeadlineContext struct {
	context.Context
	deadline time.Time
	done     chan struct{}
}

func (ctx delayedRedisDeadlineContext) Deadline() (time.Time, bool) {
	return ctx.deadline, true
}

func (ctx delayedRedisDeadlineContext) Done() <-chan struct{} { return ctx.done }

func (ctx delayedRedisDeadlineContext) Err() error {
	select {
	case <-ctx.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

func TestContextDialPreservesConnectionRefusal(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	conn, err := newRedisDialer("redis://"+address, time.Second)(ctx)
	if conn != nil {
		conn.Close()
	}
	if !errors.Is(err, syscall.ECONNREFUSED) || ctx.Err() != nil {
		t.Fatalf("dial error = %T %v, context error %v; want connection refused", err, err, ctx.Err())
	}
}
