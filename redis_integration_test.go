package linda

import (
	"errors"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/gomodule/redigo/redis"
)

// TestRedisIntegration exercises the real server's Lua and pool behavior when
// explicitly enabled. It touches only unique queue/job keys, never FLUSHDB.
func TestRedisIntegration(t *testing.T) {
	url := os.Getenv("LINDA_REDIS_URL")
	if url == "" {
		t.Skip("set LINDA_REDIS_URL to run against a real Redis server")
	}
	b, err := NewBroker(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = b.Close() })
	s, err := NewSaver(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	conn, err := redis.DialURL(url,
		redis.DialConnectTimeout(time.Second),
		redis.DialReadTimeout(time.Second),
		redis.DialWriteTimeout(time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	queue := fmt.Sprintf("linda-integration:%d", time.Now().UnixNano())
	id := queue + ":job"
	ready := fmt.Sprintf(QueueName, queue)
	reserved := fmt.Sprintf(ReservedQueueName, queue)
	delayed := fmt.Sprintf(DelayedQueueName, queue)
	t.Cleanup(func() {
		_, _ = conn.Do("DEL", ready, reserved, delayed, fmt.Sprintf(JobInfoPrefix, id))
	})
	job := &Job{
		ID: id, Queue: queue, Retry: 3,
		CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Payload:   Payload{Class: "integration", Args: []interface{}{"hello", float64(42)}},
	}
	if err := s.Put(job); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(id)
	if err != nil || !reflect.DeepEqual(got, job) {
		t.Fatalf("saved job = %+v, %v; want %+v", got, err, job)
	}
	if got, err := b.Reserve(queue, 60); got != "" || err != nil {
		t.Fatalf("empty Reserve = %q, %v", got, err)
	}
	if err := b.Push(queue, id); err != nil {
		t.Fatal(err)
	}
	if got, err := b.Reserve(queue, 60); got != id || err != nil {
		t.Fatalf("Reserve = %q, %v", got, err)
	}
	if n, err := redis.Int(conn.Do("ZCARD", reserved)); n != 1 || err != nil {
		t.Fatalf("reserved count = %d, %v", n, err)
	}
	if err := b.Release(queue, id, 0); err != nil {
		t.Fatal(err)
	}
	if n, err := redis.Int(conn.Do("ZCARD", reserved)); n != 0 || err != nil {
		t.Fatalf("reserved count after release = %d, %v", n, err)
	}
	b.MigrateExpiredJobs(queue)
	if got, err := b.Reserve(queue, 60); got != id || err != nil {
		t.Fatalf("Reserve released job = %q, %v", got, err)
	}
	// Simulate an expired reservation without waiting for wall-clock seconds.
	if _, err := conn.Do("ZADD", reserved, time.Now().Unix()-1, id); err != nil {
		t.Fatal(err)
	}
	b.MigrateExpiredJobs(queue)
	if got, err := b.Reserve(queue, 60); got != id || err != nil {
		t.Fatalf("Reserve expired job = %q, %v", got, err)
	}
	if err := b.Delete(queue, id); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{reserved, delayed} {
		if n, err := redis.Int(conn.Do("ZCARD", key)); n != 0 || err != nil {
			t.Fatalf("%s count = %d, %v", key, n, err)
		}
	}
	if err := s.Delete(id); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(id); !errors.Is(err, redis.ErrNil) {
		t.Fatalf("deleted job Get error = %v", err)
	}

	// Run a complete one-shot job through the real broker, saver and workers.
	// Retry > 0 must not cause a successful job to be scheduled again.
	job.Payload.Class = queue
	calls := 0
	RegisterWorkers(job.Payload.Class, func(args ...interface{}) error {
		calls++
		if !reflect.DeepEqual(args, job.Payload.Args) {
			t.Errorf("handler arguments = %v, want %v", args, job.Payload.Args)
		}
		Quit()
		return nil
	})
	if err := s.Put(job); err != nil {
		t.Fatal(err)
	}
	if err := b.Push(queue, id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(Close)
	if err := Init(Config{Queue: queue, Timeout: 60, Interval: time.Millisecond, PollerNum: 2, WorkerNum: 2}, b, s); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- Run() }()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		Quit()
		t.Fatal("timed out waiting for the real Redis worker")
	}
	if calls != 1 {
		t.Fatalf("one-shot handler ran %d times, want once", calls)
	}
	inspector, err := NewSaver(url)
	if err != nil {
		t.Fatal(err)
	}
	defer inspector.Close()
	completed, err := inspector.Get(id)
	if err != nil || completed.State.RunTimes != 1 || completed.State.Retries != 0 {
		t.Fatalf("completed job = %+v, %v", completed, err)
	}
	if n, err := redis.Int(conn.Do("EXISTS", ready, reserved, delayed)); n != 0 || err != nil {
		t.Fatalf("completed job still queued: %d keys, %v", n, err)
	}
}
