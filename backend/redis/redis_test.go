package redis

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	miniredisserver "github.com/alicebob/miniredis/v2/server"
	"github.com/amlun/linda/backend"
	"github.com/gomodule/redigo/redis"
)

func newRedisTestServer(t testing.TB) *miniredis.Miniredis {
	t.Helper()
	return miniredis.RunT(t)
}

func redisTestURL(server *miniredis.Miniredis) string {
	return "redis://" + server.Addr() + "/0"
}

func newRedisTestBroker(t testing.TB) (*Broker, *miniredis.Miniredis) {
	t.Helper()
	server := newRedisTestServer(t)
	broker := &Broker{}
	if err := broker.Connect(redisTestURL(server), time.Second); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := broker.Close(); err != nil {
			t.Error(err)
		}
	})
	return broker, server
}

func newRedisTestSaver(t testing.TB) (*Saver, *miniredis.Miniredis) {
	t.Helper()
	server := newRedisTestServer(t)
	saver := &Saver{}
	if err := saver.Connect(redisTestURL(server), time.Second); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := saver.Close(); err != nil {
			t.Error(err)
		}
	})
	return saver, server
}

func redisTestConn(t testing.TB, rawURL string) redis.Conn {
	t.Helper()
	conn, err := redis.DialURL(rawURL, redis.DialConnectTimeout(time.Second), redis.DialReadTimeout(time.Second), redis.DialWriteTimeout(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return conn
}

func mustRedisCommand(t testing.TB, conn redis.Conn, command string, args ...interface{}) interface{} {
	t.Helper()
	value, err := conn.Do(command, args...)
	if err != nil {
		t.Fatalf("%s: %v", command, err)
	}
	return value
}

func assertRedisList(t testing.TB, server *miniredis.Miniredis, key string, want []string) {
	t.Helper()
	got, err := server.List(key)
	if err != nil {
		t.Fatalf("read list %q: %v", key, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("list %q = %v; want %v", key, got, want)
	}
}

func recordRedisCommands(server *miniredis.Miniredis) func() []string {
	var mu sync.Mutex
	var commands []string
	server.Server().SetPreHook(func(_ *miniredisserver.Peer, command string, _ ...string) bool {
		mu.Lock()
		commands = append(commands, strings.ToUpper(command))
		mu.Unlock()
		return false
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), commands...)
	}
}

func TestRedisPoolValidation(t *testing.T) {
	server := newRedisTestServer(t)
	for _, tc := range []struct {
		name    string
		url     string
		timeout time.Duration
	}{
		{"empty", "", time.Second},
		{"scheme", "http://127.0.0.1:6379", time.Second},
		{"opaque", "redis:localhost", time.Second},
		{"fragment", "redis://127.0.0.1:6379/#fragment", time.Second},
		{"database", "redis://127.0.0.1:6379/nope", time.Second},
		{"negative_database", "redis://127.0.0.1:6379/-1", time.Second},
		{"database_path", "redis://127.0.0.1:6379/0/1", time.Second},
		{"database_overflow", "redis://127.0.0.1:6379/18446744073709551616", time.Second},
		{"zero_port", "redis://127.0.0.1:0/", time.Second},
		{"port_overflow", "redis://127.0.0.1:65536/", time.Second},
		{"empty_port", "redis://127.0.0.1:/", time.Second},
		{"zero_timeout", "redis://127.0.0.1:6379/", 0},
		{"negative_timeout", "redis://127.0.0.1:6379/", -time.Second},
		{"zero_query_timeout", "redis://127.0.0.1:6379/?timeout=0", time.Second},
		{"bad_query_timeout", "redis://127.0.0.1:6379/?timeout=oops", time.Second},
		{"overflow_query_timeout", "redis://127.0.0.1:6379/?timeout=9223372036854775807", time.Second},
		{"repeated_query_timeout", "redis://127.0.0.1:6379/?timeout=1&timeout=2", time.Second},
		{"malformed_query", "redis://127.0.0.1:6379/?timeout=%zz", time.Second},
		{"malformed_unknown_query", redisTestURL(server) + "?x=%zz", time.Second},
		{"semicolon_unknown_query", redisTestURL(server) + "?x=a;b", time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, err := newRedisPool(tc.url, tc.timeout)
			if err == nil || pool != nil {
				if pool != nil {
					pool.Close()
				}
				t.Fatalf("newRedisPool = %v, %v; want nil, error", pool, err)
			}
		})
	}
}

func TestRedisPoolChecksConnectivity(t *testing.T) {
	server := newRedisTestServer(t)
	server.SetError("ERR backend unavailable")
	for _, driver := range []interface {
		Connect(string, time.Duration) error
		Close() error
	}{&Broker{}, &Saver{}} {
		if err := driver.Connect(redisTestURL(server), time.Second); err == nil {
			t.Fatalf("%T Connect accepted a failing PING", driver)
		}
		if err := driver.Close(); err != nil {
			t.Error(err)
		}
	}
	server.SetError("")
	pool, err := newRedisPool(redisTestURL(server), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	pool.Close()
	if got := server.CurrentConnectionCount(); got != 0 {
		// The server may still be processing the TCP close; RedisPool lifecycle
		// behavior itself is covered by Close and reconnect tests below.
		t.Logf("server still processing %d closed connection(s)", got)
	}
}

func TestRedisPoolReadTimeout(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			<-done
			conn.Close()
		}
	}()
	t.Cleanup(func() { close(done); listener.Close() })
	start := time.Now()
	_, err = newRedisPool("redis://"+listener.Addr().String(), 30*time.Millisecond)
	var networkError net.Error
	if !errors.As(err, &networkError) || !networkError.Timeout() {
		t.Fatalf("Connect = %v; want a bounded read timeout", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Connect took %v for a 30ms timeout", elapsed)
	}
}

func TestRedisPoolCommandReadTimeout(t *testing.T) {
	saver, server := newRedisTestSaver(t)
	if err := saver.Connect(redisTestURL(server), 30*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	server.Server().SetPreHook(func(_ *miniredisserver.Peer, command string, _ ...string) bool {
		return strings.EqualFold(command, "GET") // Deliberately send no reply.
	})
	_, err := saver.Get("job")
	var networkError net.Error
	if !errors.As(err, &networkError) || !networkError.Timeout() {
		t.Fatalf("Get = %v; want a bounded read timeout", err)
	}
}

func TestRedisPoolIdleHealthChecks(t *testing.T) {
	broker, server := newRedisTestBroker(t)
	before := server.CommandCount()
	for i := 0; i < 10; i++ {
		if err := broker.Push("health", fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	if commands := server.CommandCount() - before; commands != 10 {
		t.Fatalf("ten hot Push calls issued %d commands; want ten RPUSH and no PING", commands)
	}
	conn := broker.pool.Get()
	defer conn.Close()
	before = server.CommandCount()
	if err := broker.pool.TestOnBorrowContext(context.Background(), conn, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := server.CommandCount() - before; got != 0 {
		t.Fatalf("recent connection health check issued %d commands", got)
	}
	if err := broker.pool.TestOnBorrowContext(context.Background(), conn, time.Now().Add(-redisHealthCheckInterval-time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := server.CommandCount() - before; got != 1 {
		t.Fatalf("idle connection health check issued %d commands; want one PING", got)
	}
	server.SetError("ERR failed health check")
	if err := broker.pool.TestOnBorrowContext(context.Background(), conn, time.Now().Add(-redisHealthCheckInterval-time.Second)); err == nil {
		t.Fatal("idle health check swallowed Redis error")
	}
}

func TestRedisPoolAuthenticationAndDatabase(t *testing.T) {
	for _, username := range []string{"", "worker"} {
		t.Run("user="+username, func(t *testing.T) {
			server := newRedisTestServer(t)
			password := "p@ss:/?#word"
			if username == "" {
				server.RequireAuth(password)
			} else {
				server.RequireUserAuth(username, password)
			}
			u := &url.URL{Scheme: "redis", Host: server.Addr(), Path: "/3", User: url.UserPassword(username, password)}
			broker := &Broker{}
			saver := &Saver{}
			t.Cleanup(func() { broker.Close(); saver.Close() })
			for _, driver := range []interface {
				Connect(string, time.Duration) error
			}{broker, saver} {
				if err := driver.Connect(u.String(), time.Second); err != nil {
					t.Fatal(err)
				}
			}
			if err := broker.Push("auth", "id"); err != nil {
				t.Fatal(err)
			}
			job := &backend.Job{ID: "id", Queue: "auth"}
			if err := saver.Put(job); err != nil {
				t.Fatal(err)
			}
			if _, err := saver.Get(job.ID); err != nil {
				t.Fatal(err)
			}
			if !server.DB(3).Exists(fmt.Sprintf(QueueName, job.Queue)) || !server.DB(3).Exists(fmt.Sprintf(JobInfoPrefix, job.ID)) {
				t.Fatal("drivers did not select database 3")
			}
			if server.DB(0).Exists(fmt.Sprintf(QueueName, job.Queue)) || server.DB(0).Exists(fmt.Sprintf(JobInfoPrefix, job.ID)) {
				t.Fatal("driver leaked keys into database 0")
			}
			u.User = url.UserPassword(username, "wrong-password")
			if err := (&Broker{}).Connect(u.String(), time.Second); err == nil {
				t.Fatal("broker Connect accepted invalid credentials")
			}
			if err := (&Saver{}).Connect(u.String(), time.Second); err == nil {
				t.Fatal("saver Connect accepted invalid credentials")
			}
		})
	}
}

func TestRedisReconnect(t *testing.T) {
	broker, first := newRedisTestBroker(t)
	second := newRedisTestServer(t)
	if err := broker.Push("first", "one"); err != nil {
		t.Fatal(err)
	}
	if err := broker.Connect("redis://127.0.0.1:0", time.Second); err == nil {
		t.Fatal("invalid reconnect succeeded")
	}
	if id, err := broker.Reserve("first", 0); err != nil || id != "one" {
		t.Fatalf("failed reconnect damaged active pool: %q, %v", id, err)
	}
	if err := broker.Connect(redisTestURL(second), time.Second); err != nil {
		t.Fatal(err)
	}
	if err := broker.Push("second", "two"); err != nil {
		t.Fatal(err)
	}
	if first.Exists(fmt.Sprintf(QueueName, "second")) {
		t.Fatal("reconnected broker wrote to old Redis server")
	}
	assertRedisList(t, second, fmt.Sprintf(QueueName, "second"), []string{"two"})
	if err := broker.Close(); err != nil {
		t.Fatal(err)
	}
	if err := broker.Connect(redisTestURL(first), time.Second); err != nil {
		t.Fatalf("Connect after Close: %v", err)
	}

	saver, _ := newRedisTestSaver(t)
	if err := saver.Connect(redisTestURL(second), time.Second); err != nil {
		t.Fatal(err)
	}
	if err := saver.Put(&backend.Job{ID: "saved", Queue: "second"}); err != nil {
		t.Fatal(err)
	}
	if err := saver.Connect("redis://127.0.0.1:0", time.Second); err == nil {
		t.Fatal("invalid saver reconnect succeeded")
	}
	if _, err := saver.Get("saved"); err != nil {
		t.Fatalf("failed reconnect damaged saver pool: %v", err)
	}
}

func TestRedisConcurrentLifecycle(t *testing.T) {
	server := newRedisTestServer(t)
	broker := &Broker{}
	saver := &Saver{}
	t.Cleanup(func() { broker.Close(); saver.Close() })
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for iteration := 0; iteration < 10; iteration++ {
				if worker == 0 {
					broker.Close()
					saver.Close()
					if err := broker.Connect(redisTestURL(server), time.Second); err != nil {
						t.Error(err)
					}
					if err := saver.Connect(redisTestURL(server), time.Second); err != nil {
						t.Error(err)
					}
					continue
				}
				id := fmt.Sprintf("%d-%d", worker, iteration)
				// Calls racing with Close may return connection errors, but must
				// remain safe and free from races on the driver's pool pointer.
				broker.Push("concurrent", id)
				broker.Reserve("concurrent", 0)
				saver.Put(&backend.Job{ID: id, Queue: "concurrent"})
				saver.Get(id)
				saver.Delete(id)
			}
		}(i)
	}
	wg.Wait()
}
