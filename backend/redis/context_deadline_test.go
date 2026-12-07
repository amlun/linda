package redis

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	miniredisserver "github.com/alicebob/miniredis/v2/server"
	"github.com/gomodule/redigo/redis"
)

func TestContextCommandDeadlineSourceAndPoolRecovery(t *testing.T) {
	for _, method := range []string{"push", "later", "put", "get", "delete", "stats", "cancel", "health check"} {
		for _, tc := range []struct {
			name          string
			driverTimeout time.Duration
			callerTimeout time.Duration
			attempts      int
			wantContext   bool
		}{
			{"caller deadline", time.Second, 2 * time.Millisecond, 32, true},
			{"driver timeout", 30 * time.Millisecond, time.Second, 1, false},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				server, command, call := newRedisContextCommand(t, method, tc.driverTimeout)
				server.Server().SetPreHook(func(_ *miniredisserver.Peer, got string, _ ...string) bool {
					return strings.EqualFold(got, command) // Accept the command but send no reply.
				})
				for attempt := range tc.attempts {
					ctx, cancel := context.WithTimeout(context.Background(), tc.callerTimeout)
					err := call(ctx)
					ctxErr := ctx.Err()
					cancel()
					if tc.wantContext {
						if !errors.Is(err, context.DeadlineExceeded) {
							t.Fatalf("attempt %d: short caller deadline returned %T %v; want context.DeadlineExceeded", attempt, err, err)
						}
					} else {
						var networkError net.Error
						if !errors.As(err, &networkError) || !networkError.Timeout() || errors.Is(err, context.DeadlineExceeded) || ctxErr != nil {
							t.Fatalf("earlier driver timeout = %T %v, context error %v; want network timeout", err, err, ctxErr)
						}
					}
				}
				server.Server().SetPreHook(nil)
				if err := call(context.Background()); err != nil {
					t.Fatalf("same pool did not recover after timeout: %v", err)
				}
			})
		}
	}
}

func TestContextInitializationDeadlineAndPoolRecovery(t *testing.T) {
	for _, command := range []string{"AUTH", "SELECT"} {
		for _, tc := range []struct {
			name          string
			driverTimeout time.Duration
			callerTimeout time.Duration
			attempts      int
			wantContext   bool
		}{
			{"caller deadline", time.Second, 2 * time.Millisecond, 32, true},
			{"driver timeout", 30 * time.Millisecond, time.Second, 1, false},
		} {
			t.Run(command+"/"+tc.name, func(t *testing.T) {
				server := newRedisTestServer(t)
				server.RequireAuth("secret")
				pool := &redis.Pool{MaxIdle: 1, DialContext: newRedisDialer("redis://:secret@"+server.Addr()+"/1", tc.driverTimeout)}
				t.Cleanup(func() { pool.Close() })
				server.Server().SetPreHook(func(_ *miniredisserver.Peer, got string, _ ...string) bool {
					return strings.EqualFold(got, command)
				})
				for attempt := range tc.attempts {
					ctx, cancel := context.WithTimeout(context.Background(), tc.callerTimeout)
					conn, err := getRedisConnectionContext(ctx, pool)
					if conn != nil {
						conn.Close()
					}
					ctxErr := ctx.Err()
					cancel()
					if tc.wantContext {
						if !errors.Is(err, context.DeadlineExceeded) {
							t.Fatalf("attempt %d: initialization deadline returned %T %v; want context.DeadlineExceeded", attempt, err, err)
						}
					} else {
						var networkError net.Error
						if !errors.As(err, &networkError) || !networkError.Timeout() || errors.Is(err, context.DeadlineExceeded) || ctxErr != nil {
							t.Fatalf("earlier initialization network timeout = %T %v, context error %v", err, err, ctxErr)
						}
					}
				}
				server.Server().SetPreHook(nil)
				conn, err := getRedisConnectionContext(context.Background(), pool)
				if err != nil {
					t.Fatalf("pool did not recover after initialization timeout: %v", err)
				}
				defer conn.Close()
				if _, err := conn.Do("SET", "selected-db", "value"); err != nil {
					t.Fatalf("recovered connection did not authenticate: %v", err)
				}
				if !server.DB(1).Exists("selected-db") || server.DB(0).Exists("selected-db") {
					t.Fatal("recovered connection did not select database 1")
				}
			})
		}
	}
}

func TestContextCommandRejectsCancelledContextBeforeSending(t *testing.T) {
	server := newRedisTestServer(t)
	conn := redisTestConn(t, redisTestURL(server))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	before := server.CommandCount()
	if _, err := doRedisContext(conn, ctx, "SET", "cancelled", "value"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled command error = %v", err)
	}
	if got := server.CommandCount() - before; got != 0 {
		t.Fatalf("cancelled context sent %d Redis commands", got)
	}
	if pong, err := redis.String(conn.Do("PING")); err != nil || pong != "PONG" {
		t.Fatalf("connection unusable after rejected command: %q, %v", pong, err)
	}
}

func TestContextCommandsPreserveRedisErrors(t *testing.T) {
	for _, method := range []string{"push", "later", "put", "get", "delete", "stats", "cancel", "health check"} {
		t.Run(method, func(t *testing.T) {
			server, _, call := newRedisContextCommand(t, method, time.Second)
			const message = "ERR command refused"
			server.SetError(message)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			err := call(ctx)
			var serverError redis.Error
			if !errors.As(err, &serverError) || string(serverError) != message {
				t.Fatalf("server error = %T %v; want redis.Error %q", err, err, message)
			}
			server.SetError("")
			if err := call(context.Background()); err != nil {
				t.Fatalf("same pool did not recover after Redis error: %v", err)
			}
		})
	}
}

func newRedisContextCommand(t *testing.T, method string, timeout time.Duration) (*miniredis.Miniredis, string, func(context.Context) error) {
	t.Helper()
	server := newRedisTestServer(t)
	broker, saver := &Broker{}, &Saver{}
	t.Cleanup(func() { broker.Close(); saver.Close() })
	if err := broker.Connect(redisTestURL(server), timeout); err != nil {
		t.Fatal(err)
	}
	if err := saver.Connect(redisTestURL(server), timeout); err != nil {
		t.Fatal(err)
	}
	job := redisTestJob()
	if err := saver.Put(job); err != nil {
		t.Fatal(err)
	}
	switch method {
	case "push":
		return server, "RPUSH", func(ctx context.Context) error { return broker.PushContext(ctx, job.Queue, job.ID) }
	case "later":
		return server, "ZADD", func(ctx context.Context) error { return broker.LaterContext(ctx, job.Queue, job.ID, 0) }
	case "put":
		return server, "SET", func(ctx context.Context) error { return saver.PutContext(ctx, job) }
	case "get":
		return server, "GET", func(ctx context.Context) error { _, err := saver.GetContext(ctx, job.ID); return err }
	case "delete":
		return server, "DEL", func(ctx context.Context) error { return saver.DeleteContext(ctx, job.ID) }
	case "stats":
		return server, "EVALSHA", func(ctx context.Context) error { _, err := broker.QueueStats(ctx, job.Queue); return err }
	case "cancel":
		return server, "EVALSHA", func(ctx context.Context) error {
			_, err := broker.Cancel(ctx, job.Queue, job.ID)
			return err
		}
	case "health check":
		return server, "PING", func(ctx context.Context) error {
			conn, err := broker.connectionContext(ctx)
			if err != nil {
				return err
			}
			defer conn.Close()
			return broker.pool.TestOnBorrowContext(ctx, conn, time.Now().Add(-redisHealthCheckInterval-time.Second))
		}
	default:
		t.Fatalf("unknown context operation %q", method)
		return nil, "", nil
	}
}
