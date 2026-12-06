package linda

import (
	"errors"
	"sync"
	"testing"
	"time"
)

func waitRuntimeMonitor(t *testing.T, monitor *sync.WaitGroup) {
	t.Helper()
	done := make(chan struct{})
	go func() { monitor.Wait(); close(done) }()
	waitRuntimeSignal(t, done)
}

func TestPollerQuitInterruptsIdleOrFailedReserve(t *testing.T) {
	for _, reserveErr := range []error{nil, errors.New("reserve failed")} {
		t.Run(fmtRuntimeReserveError(reserveErr), func(t *testing.T) {
			quit, entered := make(chan struct{}), make(chan struct{})
			var quitOnce, enteredOnce sync.Once
			t.Cleanup(func() { quitOnce.Do(func() { close(quit) }) })
			b := newRuntimeBroker(nil)
			b.reserveErr = reserveErr
			b.reserveHook = func() { enteredOnce.Do(func() { close(entered) }) }
			p, err := newPoller(b, quit)
			if err != nil {
				t.Fatal(err)
			}
			var monitor sync.WaitGroup
			p.poll(make(chan string), "jobs", 30, time.Hour, &monitor)
			waitRuntimeSignal(t, entered)
			quitOnce.Do(func() { close(quit) })
			waitRuntimeMonitor(t, &monitor)
			if calls, _, _ := b.counts(); calls != 1 {
				t.Fatalf("poller spun instead of waiting: %d reservations", calls)
			}
		})
	}
}

func fmtRuntimeReserveError(err error) string {
	if err == nil {
		return "empty queue"
	}
	return "broker error"
}

func TestPollerQuitWithUndeliveredReservation(t *testing.T) {
	quit, entered := make(chan struct{}), make(chan struct{})
	var quitOnce sync.Once
	t.Cleanup(func() { quitOnce.Do(func() { close(quit) }) })
	b := newRuntimeBroker(nil, "job")
	b.reserveHook = func() { close(entered) }
	p, err := newPoller(b, quit)
	if err != nil {
		t.Fatal(err)
	}
	var monitor sync.WaitGroup
	p.poll(make(chan string), "jobs", 30, time.Hour, &monitor)
	waitRuntimeSignal(t, entered)
	quitOnce.Do(func() { close(quit) })
	waitRuntimeMonitor(t, &monitor)
	if !b.reserved["job"] || len(b.deleted) != 0 || len(b.released) != 0 {
		t.Fatalf("undelivered reservation was lost: reserved=%v delete=%v release=%v", b.reserved, b.deleted, b.released)
	}
}

func TestPollerQuitDuringMigrationDoesNotReserve(t *testing.T) {
	quit, entered, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var quitOnce, releaseOnce sync.Once
	t.Cleanup(func() {
		quitOnce.Do(func() { close(quit) })
		releaseOnce.Do(func() { close(release) })
	})
	b := newRuntimeBroker(nil)
	b.migrateHook = func() { close(entered); <-release }
	p, err := newPoller(b, quit)
	if err != nil {
		t.Fatal(err)
	}
	var monitor sync.WaitGroup
	p.poll(make(chan string), "jobs", 30, time.Hour, &monitor)
	waitRuntimeSignal(t, entered)
	quitOnce.Do(func() { close(quit) })
	releaseOnce.Do(func() { close(release) })
	waitRuntimeMonitor(t, &monitor)
	if calls, _, _ := b.counts(); calls != 0 {
		t.Fatalf("poller reserved after observing shutdown: %d calls", calls)
	}
}
