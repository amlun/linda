package linda

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestWorkerUsesConfiguredRetryDelay(t *testing.T) {
	job := &Job{ID: "job", Queue: "jobs", Retry: 4, Payload: Payload{Class: t.Name()}}
	RegisterWorkers(job.Payload.Class, func(...interface{}) error { return errors.New("temporary") })
	b := newRuntimeBroker(nil)
	b.reserved[job.ID] = true
	s := newRuntimeSaver(nil, job)
	w, err := newWorker(t.Name(), b, s, "jobs")
	if err != nil {
		t.Fatal(err)
	}
	w.retryDelaySeconds = 7
	jobs := make(chan string, 1)
	jobs <- job.ID
	close(jobs)
	var monitor sync.WaitGroup
	w.work(jobs, &monitor)
	monitor.Wait()
	if len(b.released) != 1 || b.released[0].delay != 7 {
		t.Fatalf("release = %+v", b.released)
	}
}

func TestWorkerOnExhaustedFiresAfterTerminalAck(t *testing.T) {
	var calls atomic.Int32
	var gotRetries atomic.Int64
	observe := func(job *Job) {
		calls.Add(1)
		gotRetries.Store(job.State.Retries)
		job.State.Retries = -1
	}
	job := &Job{ID: "job", Queue: "jobs", Retry: 1, Payload: Payload{Class: t.Name()}}
	RegisterWorkers(job.Payload.Class, func(...interface{}) error { return errors.New("failed") })
	b := newRuntimeBroker(nil)
	b.reserved[job.ID] = true
	s := newRuntimeSaver(nil, job)
	w := workerWithObserver(t, b, s, observe)
	runWorkerIDs(t, w, job.ID)
	if calls.Load() != 1 || gotRetries.Load() != 1 {
		t.Fatalf("exhausted callback calls=%d retries=%d", calls.Load(), gotRetries.Load())
	}
	if s.saved(job.ID).State.Retries != 1 {
		t.Fatal("callback mutated the saved job")
	}

	calls.Store(0)
	success := &Job{ID: "ok", Queue: "jobs", Retry: 1, Payload: Payload{Class: t.Name() + "-ok"}}
	RegisterWorkers(success.Payload.Class, func(...interface{}) error { return nil })
	b = newRuntimeBroker(nil)
	b.reserved[success.ID] = true
	s = newRuntimeSaver(nil, success)
	w = workerWithObserver(t, b, s, observe)
	runWorkerIDs(t, w, success.ID)
	if calls.Load() != 0 {
		t.Fatal("successful job was reported exhausted")
	}

	calls.Store(0)
	pending := &Job{ID: "again", Queue: "jobs", Retry: 3, Payload: Payload{Class: t.Name() + "-again"}}
	RegisterWorkers(pending.Payload.Class, func(...interface{}) error { return errors.New("failed") })
	b = newRuntimeBroker(nil)
	b.reserved[pending.ID] = true
	s = newRuntimeSaver(nil, pending)
	w = workerWithObserver(t, b, s, observe)
	runWorkerIDs(t, w, pending.ID)
	if calls.Load() != 0 || len(b.released) != 1 {
		t.Fatalf("retry was treated as terminal: calls=%d released=%v", calls.Load(), b.released)
	}
}

func TestWorkerOnExhaustedWaitsForAcknowledgment(t *testing.T) {
	calls := 0
	job := &Job{ID: "job", Queue: "jobs", Retry: 1, Payload: Payload{Class: t.Name()}, State: State{Retries: 1}}
	handled := 0
	RegisterWorkers(job.Payload.Class, func(...interface{}) error {
		handled++
		return errors.New("failed")
	})
	b := newRuntimeBroker(nil)
	b.reserved[job.ID] = true
	b.deleteErr = errors.New("ack failed")
	s := newRuntimeSaver(nil, job)
	w := workerWithObserver(t, b, s, func(*Job) { calls++ })
	runWorkerIDs(t, w, job.ID)
	if handled != 0 || calls != 0 || !b.reserved[job.ID] {
		t.Fatalf("handler=%d callback=%d reserved=%v", handled, calls, b.reserved[job.ID])
	}
	b.deleteErr = nil
	w = workerWithObserver(t, b, s, func(*Job) { calls++ })
	runWorkerIDs(t, w, job.ID)
	if handled != 0 || calls != 1 || b.reserved[job.ID] {
		t.Fatalf("redelivery handler=%d callback=%d reserved=%v", handled, calls, b.reserved[job.ID])
	}
}

func TestWorkerOnExhaustedPanicDoesNotStopTheWorker(t *testing.T) {
	first := &Job{ID: "first", Queue: "jobs", Retry: 1, Payload: Payload{Class: t.Name()}}
	second := &Job{ID: "second", Queue: "jobs", Retry: 1, Payload: Payload{Class: t.Name() + "-ok"}}
	RegisterWorkers(first.Payload.Class, func(...interface{}) error { return errors.New("failed") })
	var ran atomic.Bool
	RegisterWorkers(second.Payload.Class, func(...interface{}) error {
		ran.Store(true)
		return nil
	})
	b := newRuntimeBroker(nil)
	b.reserved[first.ID] = true
	b.reserved[second.ID] = true
	s := newRuntimeSaver(nil, first, second)
	w := workerWithObserver(t, b, s, func(*Job) { panic("observer failed") })
	runWorkerIDs(t, w, first.ID, second.ID)
	if !ran.Load() || b.reserved[first.ID] || b.reserved[second.ID] {
		t.Fatalf("second job ran=%v reserved first=%v second=%v", ran.Load(), b.reserved[first.ID], b.reserved[second.ID])
	}
}

func TestWorkerRenewsLeaseUntilAttemptFinishes(t *testing.T) {
	job := &Job{ID: "job", Queue: "jobs", Retry: 1, Payload: Payload{Class: t.Name()}}
	broker := &renewRuntimeBroker{runtimeFakeBroker: newRuntimeBroker(nil, job.ID)}
	saver := newRuntimeSaver(nil, job)
	started := make(chan struct{})
	RegisterWorkers(job.Payload.Class, func(...interface{}) error {
		close(started)
		deadline := time.Now().Add(2 * time.Second)
		for broker.renewals.Load() < 2 {
			if time.Now().After(deadline) {
				return errors.New("lease was not renewed")
			}
			time.Sleep(5 * time.Millisecond)
		}
		Quit()
		return nil
	})
	Close()
	t.Cleanup(Close)
	config := runtimeTestConfig()
	config.Interval = 20 * time.Millisecond
	config.LeaseRenew = 15 * time.Millisecond
	result := startTestRuntime(t, config, broker, saver)
	waitRuntimeSignal(t, started)
	waitRuntimeResult(t, result)
	if broker.renewals.Load() < 2 {
		t.Fatalf("renewals = %d", broker.renewals.Load())
	}
	if broker.renewTimeout.Load() != config.Timeout {
		t.Fatalf("renewal timeout = %d", broker.renewTimeout.Load())
	}
	if len(broker.deleted) != 1 || broker.deleted[0].id != job.ID {
		t.Fatalf("deleted = %+v", broker.deleted)
	}
}

func TestLeaseRenewalCoversSlowGet(t *testing.T) {
	job := &Job{ID: "job", Queue: "jobs", Payload: Payload{Class: t.Name()}}
	RegisterWorkers(job.Payload.Class, func(...interface{}) error { return nil })
	started, release := make(chan struct{}), make(chan struct{})
	saver := &blockingGetSaver{runtimeFakeSaver: newRuntimeSaver(nil, job), started: started, release: release}
	broker := &renewRuntimeBroker{runtimeFakeBroker: newRuntimeBroker(nil)}
	renewed := make(chan struct{})
	broker.onRenew = func() {
		select {
		case <-renewed:
		default:
			close(renewed)
		}
	}
	w, err := newWorker(t.Name(), broker, saver, "jobs")
	if err != nil {
		t.Fatal(err)
	}
	w.leaseRenew = time.Second
	w.leaseTimeout = 2
	reservations := make(chan Reservation, 1)
	reservations <- Reservation{
		ID: job.ID, Queue: "jobs", Token: "token", ExpiresAt: time.Now().Add(2 * time.Second),
	}
	close(reservations)
	var monitor sync.WaitGroup
	w.workReservations(reservations, &monitor)
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("Get did not start")
	}
	select {
	case <-renewed:
	case <-time.After(1500 * time.Millisecond):
		t.Fatal("slow Get reached the original lease expiry before renewal")
	}
	close(release)
	waitRuntimeMonitor(t, &monitor)
}

func TestLeaseRenewalAccountsForExistingExpiry(t *testing.T) {
	broker := &renewRuntimeBroker{runtimeFakeBroker: newRuntimeBroker(nil)}
	w, err := newWorker(t.Name(), broker, newRuntimeSaver(nil), "jobs")
	if err != nil {
		t.Fatal(err)
	}
	w.leaseRenew = time.Second
	w.leaseTimeout = 30
	stop := w.holdLease(Reservation{
		ID: "job", Queue: "jobs", Token: "token", ExpiresAt: time.Now().Add(400 * time.Millisecond),
	})
	defer stop()
	deadline := time.Now().Add(300 * time.Millisecond)
	for broker.attempts.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("renewal waited for the full interval instead of the remaining lease")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestLeaseRenewalRetriesTransientErrors(t *testing.T) {
	broker := &renewRuntimeBroker{runtimeFakeBroker: newRuntimeBroker(nil)}
	broker.transientLeft.Store(2)
	w, err := newWorker(t.Name(), broker, newRuntimeSaver(nil), "jobs")
	if err != nil {
		t.Fatal(err)
	}
	w.leaseRenew = 20 * time.Millisecond
	w.leaseTimeout = 30
	stop := w.holdLease(Reservation{
		ID: "job", Queue: "jobs", Token: "token", ExpiresAt: time.Now().Add(time.Minute),
	})
	defer stop()
	deadline := time.Now().Add(time.Second)
	for broker.renewals.Load() < 1 {
		if time.Now().After(deadline) {
			t.Fatalf("renewal stopped after transient errors: attempts=%d", broker.attempts.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	if broker.attempts.Load() < 3 {
		t.Fatalf("attempts = %d; want the two failures and a later success", broker.attempts.Load())
	}
}

func TestRenewWaitUsesEarlierExpiry(t *testing.T) {
	w := &worker{leaseRenew: time.Second}
	if got := w.nextRenewWait(time.Time{}, false); got != time.Second {
		t.Fatalf("unset expiry wait = %s", got)
	}
	got := w.nextRenewWait(time.Now().Add(400*time.Millisecond), false)
	if got < 150*time.Millisecond || got > 250*time.Millisecond {
		t.Fatalf("halfway wait = %s", got)
	}
	if got := w.nextRenewWait(time.Now().Add(-time.Second), true); got < 10*time.Millisecond {
		t.Fatalf("error retry wait = %s", got)
	}
}

type blockingGetSaver struct {
	*runtimeFakeSaver
	started chan struct{}
	release chan struct{}
}

func (s *blockingGetSaver) Get(id string) (*Job, error) {
	close(s.started)
	<-s.release
	return s.runtimeFakeSaver.Get(id)
}

func TestLeaseRenewalStopsAfterLostLease(t *testing.T) {
	broker := &renewRuntimeBroker{runtimeFakeBroker: newRuntimeBroker(nil), fail: true}
	w, err := newWorker(t.Name(), broker, newRuntimeSaver(nil), "jobs")
	if err != nil {
		t.Fatal(err)
	}
	w.renewer = broker
	w.leaseRenew = 10 * time.Millisecond
	w.leaseTimeout = 30
	stop := w.holdLease(Reservation{ID: "job", Queue: "jobs", Token: "token"})
	time.Sleep(40 * time.Millisecond)
	stop()
	attempts := broker.attempts.Load()
	if attempts != 1 {
		t.Fatalf("renewal attempts = %d", attempts)
	}
	time.Sleep(30 * time.Millisecond)
	if broker.attempts.Load() != attempts {
		t.Fatal("renewal continued after the lease was lost")
	}
	silent := w.holdLease(Reservation{ID: "job", Queue: "jobs"})
	silent()
	if broker.attempts.Load() != attempts {
		t.Fatal("renewal ran without a token")
	}
}

func TestPollerDoesNotInheritReserveReadyFromAWrapper(t *testing.T) {
	broker := &readyPollBroker{runtimeFakeBroker: newRuntimeBroker(nil, "job")}
	quit := make(chan struct{})
	p, err := newPoller(broker, quit)
	if err != nil {
		t.Fatal(err)
	}
	jobs := make(chan Reservation, 1)
	var monitor sync.WaitGroup
	p.pollReservations(jobs, "jobs", 30, time.Hour, &monitor)
	select {
	case got := <-jobs:
		if got.ID != "job" || got.Queue != "jobs" {
			t.Fatalf("reservation = %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for Reserve")
	}
	close(quit)
	waitRuntimeMonitor(t, &monitor)
	if broker.readyCalls.Load() != 0 || broker.migrateCalls.Load() == 0 {
		t.Fatalf("ready=%d migrate=%d", broker.readyCalls.Load(), broker.migrateCalls.Load())
	}
}

func TestPollerLeasePathIgnoresReserveReady(t *testing.T) {
	base := &runtimeBackendLeaseBroker{runtimeFakeBroker: newRuntimeBroker(nil)}
	broker := &leaseAndReadyBroker{runtimeBackendLeaseBroker: base}
	delivered := make(chan struct{})
	base.reserveLease = func(context.Context, string, int64) (Reservation, error) {
		select {
		case <-delivered:
			return Reservation{}, nil
		default:
			close(delivered)
			return Reservation{ID: "job", Queue: "jobs", Token: "token"}, nil
		}
	}
	quit := make(chan struct{})
	p, err := newPoller(broker, quit)
	if err != nil {
		t.Fatal(err)
	}
	jobs := make(chan Reservation, 1)
	var monitor sync.WaitGroup
	p.pollReservations(jobs, "jobs", 30, time.Hour, &monitor)
	select {
	case got := <-jobs:
		if got.Token != "token" {
			t.Fatalf("reservation = %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for lease reservation")
	}
	close(quit)
	waitRuntimeMonitor(t, &monitor)
	if broker.readyCalls.Load() != 0 || base.legacyCalls.Load() != 0 {
		t.Fatalf("ready=%d legacy=%d", broker.readyCalls.Load(), base.legacyCalls.Load())
	}
}

type renewRuntimeBroker struct {
	*runtimeFakeBroker
	renewals      atomic.Int32
	attempts      atomic.Int32
	renewTimeout  atomic.Int64
	transientLeft atomic.Int32
	fail          bool
	onRenew       func()
}

func (b *renewRuntimeBroker) ReserveLease(context.Context, string, int64) (Reservation, error) {
	id, err := b.Reserve("jobs", 30)
	if err != nil || id == "" {
		return Reservation{}, err
	}
	return Reservation{ID: id, Queue: "jobs", Token: "token", ExpiresAt: time.Now().Add(time.Minute)}, nil
}

func (b *renewRuntimeBroker) AckLease(context.Context, Reservation) error {
	return b.Delete("jobs", "job")
}

func (b *renewRuntimeBroker) ReleaseLease(_ context.Context, reservation Reservation, delay int64) error {
	return b.Release(reservation.Queue, reservation.ID, delay)
}

func (b *renewRuntimeBroker) RenewLease(_ context.Context, reservation Reservation, timeout int64) (Reservation, error) {
	b.attempts.Add(1)
	if b.onRenew != nil {
		b.onRenew()
	}
	if b.fail {
		return Reservation{}, ErrLeaseLost
	}
	if b.transientLeft.Load() > 0 {
		b.transientLeft.Add(-1)
		return Reservation{}, errors.New("temporary broker error")
	}
	b.renewals.Add(1)
	b.renewTimeout.Store(timeout)
	reservation.ExpiresAt = time.Now().Add(time.Duration(timeout) * time.Second)
	return reservation, nil
}

type readyPollBroker struct {
	*runtimeFakeBroker
	readyCalls   atomic.Int32
	migrateCalls atomic.Int32
}

func (b *readyPollBroker) MigrateExpiredJobs(string) { b.migrateCalls.Add(1) }

func (b *readyPollBroker) ReserveReady(queue string, timeout int64) (string, error) {
	b.readyCalls.Add(1)
	return b.Reserve(queue, timeout)
}

type leaseAndReadyBroker struct {
	*runtimeBackendLeaseBroker
	readyCalls atomic.Int32
}

func (b *leaseAndReadyBroker) ReserveReady(string, int64) (string, error) {
	b.readyCalls.Add(1)
	return "unexpected", nil
}

func workerWithObserver(t *testing.T, b Broker, s Saver, observe func(*Job)) *worker {
	t.Helper()
	w, err := newWorker(t.Name(), b, s, "jobs")
	if err != nil {
		t.Fatal(err)
	}
	w.onExhausted = observe
	return w
}

func runWorkerIDs(t *testing.T, w *worker, ids ...string) {
	t.Helper()
	jobs := make(chan string, len(ids))
	for _, id := range ids {
		jobs <- id
	}
	close(jobs)
	var monitor sync.WaitGroup
	w.work(jobs, &monitor)
	monitor.Wait()
}
