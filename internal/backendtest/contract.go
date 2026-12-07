// Package backendtest provides behavior checks shared by built-in driver tests.
package backendtest

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/amlun/linda/backend"
)

// Run checks the portable Broker and Saver contract. Each factory call must
// return an isolated pair and register cleanup with the supplied test.
func Run(t *testing.T, newPair func(*testing.T) (backend.Broker, backend.Saver)) {
	t.Helper()
	t.Run("Saver", func(t *testing.T) {
		_, saver := newPair(t)
		job := &backend.Job{
			ID: "任务-📨", Queue: "邮件-📬", Retry: 3,
			CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
			Payload:   backend.Payload{Class: "contract", Args: []interface{}{"hello", float64(42), true}},
		}
		if _, err := saver.Get(job.ID); err == nil {
			t.Fatal("missing job returned no error")
		}
		if contextual, ok := saver.(backend.ContextSaver); ok {
			if _, err := contextual.GetContext(context.Background(), job.ID); !errors.Is(err, backend.ErrJobNotFound) {
				t.Fatalf("portable missing-job error = %v", err)
			}
		}
		if err := saver.Put(job); err != nil {
			t.Fatal(err)
		}
		got, err := saver.Get(job.ID)
		if err != nil || !reflect.DeepEqual(got, job) {
			t.Fatalf("Get = %#v, %v; want %#v", got, err, job)
		}
		job.State.RunTimes = 2
		job.State.Retries = 1
		if err := saver.Put(job); err != nil {
			t.Fatal(err)
		}
		got, err = saver.Get(job.ID)
		if err != nil || !reflect.DeepEqual(got, job) {
			t.Fatalf("updated Get = %#v, %v; want %#v", got, err, job)
		}
		for range 2 {
			if err := saver.Delete(job.ID); err != nil {
				t.Fatal(err)
			}
		}
		if got, err := saver.Get(job.ID); got != nil || err == nil {
			t.Fatalf("deleted Get = %#v, %v", got, err)
		}
	})

	t.Run("Queue", func(t *testing.T) {
		broker, saver := newPair(t)
		const queue = "contract"
		job := &backend.Job{ID: "first", Queue: queue, Retry: 3}
		if err := saver.Put(job); err != nil {
			t.Fatal(err)
		}
		if err := broker.Push(queue, job.ID); err != nil {
			t.Fatal(err)
		}
		if err := broker.Push(queue, "second"); err != nil {
			t.Fatal(err)
		}
		if err := broker.Later(queue, "future", 3600); err != nil {
			t.Fatal(err)
		}
		assertReserved(t, broker, "other-queue", 60, "")
		assertReserved(t, broker, queue, 60, "first")
		assertReserved(t, broker, queue, 0, "second")
		assertReserved(t, broker, queue, 60, "")
		if err := broker.Release(queue, job.ID, 0); err != nil {
			t.Fatal(err)
		}
		broker.MigrateExpiredJobs(queue)
		assertReserved(t, broker, queue, 60, "first")
		for range 2 {
			if err := broker.Delete(queue, job.ID); err != nil {
				t.Fatal(err)
			}
		}
		broker.MigrateExpiredJobs(queue)
		assertReserved(t, broker, queue, 60, "")
		if got, err := saver.Get(job.ID); err != nil || got.ID != job.ID {
			t.Fatalf("acknowledgment removed saved record: %#v, %v", got, err)
		}
		if err := broker.Later(queue, "due", 0); err != nil {
			t.Fatal(err)
		}
		broker.MigrateExpiredJobs(queue)
		assertReserved(t, broker, queue, 0, "due")
		assertReserved(t, broker, queue, 0, "")
	})
}

func assertReserved(t *testing.T, broker backend.Broker, queue string, timeout int64, want string) {
	t.Helper()
	if got, err := broker.Reserve(queue, timeout); err != nil || got != want {
		t.Fatalf("Reserve(%q, %d) = %q, %v; want %q", queue, timeout, got, err, want)
	}
}
