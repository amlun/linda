package linda

import (
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func runtimeTestConfig() Config {
	return Config{Queue: "jobs", Timeout: 30, Interval: time.Hour, WorkerNum: 1}
}

func waitRuntimeSignal(t *testing.T, signal <-chan struct{}) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for runtime signal")
	}
}

func waitRuntimeResult(t *testing.T, result <-chan error) {
	t.Helper()
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for runtime result")
	}
}

func startTestRuntime(t *testing.T, c Config, b Broker, s Saver) <-chan error {
	t.Helper()
	if err := Init(c, b, s); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() { result <- Run() }()
	return result
}

func TestRuntimeUninitializedLifecycle(t *testing.T) {
	Close()
	for i := 0; i < 3; i++ {
		Quit()
		Close()
		if err := Run(); !errors.Is(err, ErrNotInitialized) {
			t.Fatalf("Run without Init = %v", err)
		}
	}
}

func TestRuntimeCloseWithoutRun(t *testing.T) {
	Close()
	t.Cleanup(Close)
	b, s := newRuntimeBroker(nil), newRuntimeSaver(nil)
	if err := Init(runtimeTestConfig(), b, s); err != nil {
		t.Fatal(err)
	}
	var callers sync.WaitGroup
	for i := 0; i < 16; i++ {
		callers.Add(2)
		go func() { defer callers.Done(); Close() }()
		go func() { defer callers.Done(); Quit() }()
	}
	callers.Wait()
	if _, closes, late := b.counts(); closes != 1 || late != 0 {
		t.Fatalf("broker counts: closed=%d late=%d", closes, late)
	}
	if _, closes, late := s.counts(); closes != 1 || late != 0 {
		t.Fatalf("saver counts: closed=%d late=%d", closes, late)
	}
	if err := Run(); !errors.Is(err, ErrNotInitialized) {
		t.Fatalf("Run after Close = %v", err)
	}
}

func TestRuntimeInitIsIdempotentAndCanReinitialize(t *testing.T) {
	Close()
	t.Cleanup(Close)
	b1, b2 := newRuntimeBroker(nil), newRuntimeBroker(nil)
	s1, s2 := newRuntimeSaver(nil), newRuntimeSaver(nil)
	var initializers sync.WaitGroup
	for i := 0; i < 16; i++ {
		initializers.Add(1)
		go func() {
			defer initializers.Done()
			if err := Init(runtimeTestConfig(), b1, s1); err != nil {
				t.Errorf("Init: %v", err)
			}
		}()
	}
	initializers.Wait()
	if err := Init(runtimeTestConfig(), b2, s2); err != nil {
		t.Fatal(err)
	}
	// A quit request made before Run must remain attached to this runtime.
	Quit()
	Quit()
	if err := Run(); err != nil {
		t.Fatal(err)
	}
	Close()
	if reserves, closes, late := b1.counts(); reserves != 0 || closes != 1 || late != 0 {
		t.Fatalf("first broker counts = reserves %d, closes %d, late %d", reserves, closes, late)
	}
	if _, closes, _ := s1.counts(); closes != 1 {
		t.Fatalf("first saver closed %d times", closes)
	}
	if _, closes, _ := b2.counts(); closes != 0 {
		t.Fatal("repeated Init replaced the active broker")
	}
	if _, closes, _ := s2.counts(); closes != 0 {
		t.Fatal("repeated Init replaced the active saver")
	}
	if err := Run(); !errors.Is(err, ErrNotInitialized) {
		t.Fatalf("Run after shutdown = %v", err)
	}

	reserved := make(chan struct{})
	var once sync.Once
	b2.reserveHook = func() { once.Do(func() { close(reserved) }) }
	result := startTestRuntime(t, runtimeTestConfig(), b2, s2)
	waitRuntimeSignal(t, reserved)
	Quit()
	waitRuntimeResult(t, result)
	if _, closes, late := b2.counts(); closes != 1 || late != 0 {
		t.Fatalf("second broker counts: closed=%d late=%d", closes, late)
	}
	if _, closes, late := s2.counts(); closes != 1 || late != 0 {
		t.Fatalf("second saver counts: closed=%d late=%d", closes, late)
	}
}

func TestRuntimeCloseWaitsForPollersAndWorkers(t *testing.T) {
	Close()
	events := &runtimeEvents{}
	job := &Job{ID: "job", Queue: "jobs", Retry: 3, Payload: Payload{Class: t.Name()}}
	workerEntered, releaseWorker := make(chan struct{}), make(chan struct{})
	pollerEntered, releasePoller := make(chan struct{}), make(chan struct{})
	var workerOnce, pollerOnce sync.Once
	t.Cleanup(func() {
		workerOnce.Do(func() { close(releaseWorker) })
		pollerOnce.Do(func() { close(releasePoller) })
		Close()
	})
	RegisterWorkers(job.Payload.Class, func(...interface{}) error {
		close(workerEntered)
		<-releaseWorker
		return nil
	})
	b := newRuntimeBroker(events, job.ID)
	s := newRuntimeSaver(events, job)
	var reservations atomic.Int64
	b.reserveHook = func() {
		if reservations.Add(1) == 2 {
			close(pollerEntered)
			<-releasePoller
		}
	}
	result := startTestRuntime(t, runtimeTestConfig(), b, s)
	waitRuntimeSignal(t, workerEntered)
	waitRuntimeSignal(t, pollerEntered)
	if err := Run(); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("concurrent Run = %v", err)
	}

	var callers sync.WaitGroup
	for i := 0; i < 16; i++ {
		callers.Add(2)
		go func() { defer callers.Done(); Quit() }()
		go func() { defer callers.Done(); Close() }()
	}
	closed := make(chan struct{})
	go func() { callers.Wait(); close(closed) }()
	assertStillOpen := func(stage string) {
		t.Helper()
		select {
		case <-closed:
			t.Fatalf("Close returned with %s still active", stage)
		case <-time.After(25 * time.Millisecond):
		}
		if _, closes, late := b.counts(); closes != 0 || late != 0 {
			t.Fatalf("broker closed with %s active: closes=%d late=%d", stage, closes, late)
		}
		if _, closes, late := s.counts(); closes != 0 || late != 0 {
			t.Fatalf("saver closed with %s active: closes=%d late=%d", stage, closes, late)
		}
	}
	assertStillOpen("poller and worker")
	pollerOnce.Do(func() { close(releasePoller) })
	assertStillOpen("worker")
	workerOnce.Do(func() { close(releaseWorker) })
	waitRuntimeSignal(t, closed)
	waitRuntimeResult(t, result)
	if _, closes, late := b.counts(); closes != 1 || late != 0 {
		t.Fatalf("broker counts after shutdown: closed=%d late=%d", closes, late)
	}
	if puts, closes, late := s.counts(); puts != 1 || closes != 1 || late != 0 {
		t.Fatalf("saver counts after shutdown: put=%d closed=%d late=%d", puts, closes, late)
	}
	want := []string{"saver.get:job", "saver.put:job", "broker.delete:job", "broker.close", "saver.close"}
	if got := events.snapshot(); !reflect.DeepEqual(got, want) {
		t.Fatalf("shutdown ordering = %v, want %v", got, want)
	}
}

func TestRuntimeInitWaitsForClosingRuntime(t *testing.T) {
	Close()
	b1, b2 := newRuntimeBroker(nil), newRuntimeBroker(nil)
	s1, s2 := newRuntimeSaver(nil), newRuntimeSaver(nil)
	reserved1, reserved2 := make(chan struct{}), make(chan struct{})
	closing, releaseClose := make(chan struct{}), make(chan struct{})
	var reserveOnce1, reserveOnce2, releaseOnce sync.Once
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(releaseClose) })
		Close()
	})
	b1.reserveHook = func() { reserveOnce1.Do(func() { close(reserved1) }) }
	b2.reserveHook = func() { reserveOnce2.Do(func() { close(reserved2) }) }
	b1.closeHook = func() { close(closing); <-releaseClose }
	oldResult := startTestRuntime(t, runtimeTestConfig(), b1, s1)
	waitRuntimeSignal(t, reserved1)
	Quit()
	waitRuntimeSignal(t, closing)

	initialized := make(chan error, 1)
	go func() { initialized <- Init(runtimeTestConfig(), b2, s2) }()
	select {
	case err := <-initialized:
		t.Fatalf("Init returned before old backend Close finished: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	releaseOnce.Do(func() { close(releaseClose) })
	waitRuntimeResult(t, initialized)
	newResult := make(chan error, 1)
	go func() { newResult <- Run() }()
	waitRuntimeSignal(t, reserved2)
	waitRuntimeResult(t, oldResult)
	if _, closes, _ := b2.counts(); closes != 0 {
		t.Fatal("old Run closed the new runtime's broker")
	}
	Quit()
	waitRuntimeResult(t, newResult)
	for _, backend := range []*runtimeFakeBroker{b1, b2} {
		if _, closes, late := backend.counts(); closes != 1 || late != 0 {
			t.Fatalf("broker counts: closed=%d late=%d", closes, late)
		}
	}
}

func TestRuntimePollerCountAndCapturedConfig(t *testing.T) {
	for _, pollerCount := range []int{0, 3} {
		t.Run(fmtRuntimePollerCount(pollerCount), func(t *testing.T) {
			Close()
			c := runtimeTestConfig()
			c.PollerNum = pollerCount
			wantCount := pollerCount
			if wantCount == 0 {
				wantCount = 1
			}
			b, s := newRuntimeBroker(nil), newRuntimeSaver(nil)
			entered := make(chan struct{}, wantCount)
			release := make(chan struct{})
			var releaseOnce sync.Once
			t.Cleanup(func() { releaseOnce.Do(func() { close(release) }); Close() })
			b.reserveHook = func() { entered <- struct{}{}; <-release }
			if err := Init(c, b, s); err != nil {
				t.Fatal(err)
			}
			// Changes to the caller's value and repeated Init must not replace
			// the configuration captured for this runtime.
			c.Queue, c.Timeout, c.PollerNum = "changed", 999, 9
			if err := Init(c, newRuntimeBroker(nil), newRuntimeSaver(nil)); err != nil {
				t.Fatal(err)
			}
			result := make(chan error, 1)
			go func() { result <- Run() }()
			for i := 0; i < wantCount; i++ {
				waitRuntimeSignal(t, entered)
			}
			b.mu.Lock()
			requests := append([]runtimeReservation(nil), b.reservations...)
			b.mu.Unlock()
			if len(requests) != wantCount {
				t.Fatalf("poller count = %d, want %d", len(requests), wantCount)
			}
			for _, request := range requests {
				if request != (runtimeReservation{"jobs", 30}) {
					t.Fatalf("changed run configuration: %+v", request)
				}
			}
			Quit()
			releaseOnce.Do(func() { close(release) })
			waitRuntimeResult(t, result)
		})
	}
}

func fmtRuntimePollerCount(count int) string {
	if count == 0 {
		return "default one poller"
	}
	return "multiple pollers"
}
