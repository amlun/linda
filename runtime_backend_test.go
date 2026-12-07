package linda

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type runtimeBackendLeaseBroker struct {
	*runtimeFakeBroker
	reserveLease func(context.Context, string, int64) (Reservation, error)
	ackLease     func(context.Context, Reservation) error
	releaseLease func(context.Context, Reservation, int64) error
	legacyCalls  atomic.Int64
	reserveCalls atomic.Int64
	ackCalls     atomic.Int64
	releaseCalls atomic.Int64
}

func (b *runtimeBackendLeaseBroker) MigrateExpiredJobs(string) { b.legacyCalls.Add(1) }
func (b *runtimeBackendLeaseBroker) Reserve(string, int64) (string, error) {
	b.legacyCalls.Add(1)
	return "", errors.New("unexpected ID-only reserve")
}
func (b *runtimeBackendLeaseBroker) Delete(string, string) error {
	b.legacyCalls.Add(1)
	return errors.New("unexpected ID-only acknowledgment")
}
func (b *runtimeBackendLeaseBroker) Release(string, string, int64) error {
	b.legacyCalls.Add(1)
	return errors.New("unexpected ID-only release")
}
func (b *runtimeBackendLeaseBroker) ReserveLease(ctx context.Context, queue string, timeout int64) (Reservation, error) {
	b.reserveCalls.Add(1)
	if b.reserveLease != nil {
		return b.reserveLease(ctx, queue, timeout)
	}
	return Reservation{}, ctx.Err()
}
func (b *runtimeBackendLeaseBroker) AckLease(ctx context.Context, reservation Reservation) error {
	b.ackCalls.Add(1)
	if b.ackLease != nil {
		return b.ackLease(ctx, reservation)
	}
	b.events.add("lease.ack:" + reservation.Token)
	return ctx.Err()
}
func (b *runtimeBackendLeaseBroker) ReleaseLease(ctx context.Context, reservation Reservation, delay int64) error {
	b.releaseCalls.Add(1)
	if b.releaseLease != nil {
		return b.releaseLease(ctx, reservation, delay)
	}
	b.events.add("lease.release:" + reservation.Token)
	return ctx.Err()
}

type runtimeBackendAtomic struct {
	enqueue      func(context.Context, *Job, int64) error
	finish       func(context.Context, Reservation, *Job, Completion) error
	enqueueCalls atomic.Int64
	finishCalls  atomic.Int64
}

func (a *runtimeBackendAtomic) Enqueue(ctx context.Context, job *Job, delay int64) error {
	a.enqueueCalls.Add(1)
	if a.enqueue != nil {
		return a.enqueue(ctx, job, delay)
	}
	return ctx.Err()
}
func (a *runtimeBackendAtomic) Finish(ctx context.Context, reservation Reservation, job *Job, completion Completion) error {
	a.finishCalls.Add(1)
	if a.finish != nil {
		return a.finish(ctx, reservation, job, completion)
	}
	return ctx.Err()
}

type runtimeBackendAtomicBroker struct {
	*runtimeBackendLeaseBroker
	pairedSaver Saver
	coordinator AtomicBackend
}

func (b *runtimeBackendAtomicBroker) AtomicWith(s Saver) AtomicBackend {
	if s == b.pairedSaver {
		return b.coordinator
	}
	return nil
}

type runtimeBackendContextSaver struct {
	*runtimeFakeSaver
	get            func(context.Context, string) (*Job, error)
	put            func(context.Context, *Job) error
	getCalls       atomic.Int64
	putCalls       atomic.Int64
	deleteCalls    atomic.Int64
	legacyGetCalls atomic.Int64
	legacyPutCalls atomic.Int64
	legacyDelCalls atomic.Int64
}

func (s *runtimeBackendContextSaver) Get(id string) (*Job, error) {
	s.legacyGetCalls.Add(1)
	return s.GetContext(context.Background(), id)
}
func (s *runtimeBackendContextSaver) Put(job *Job) error {
	s.legacyPutCalls.Add(1)
	return s.PutContext(context.Background(), job)
}
func (s *runtimeBackendContextSaver) Delete(id string) error {
	s.legacyDelCalls.Add(1)
	return s.DeleteContext(context.Background(), id)
}
func (s *runtimeBackendContextSaver) GetContext(ctx context.Context, id string) (*Job, error) {
	s.getCalls.Add(1)
	if s.get != nil {
		return s.get(ctx, id)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.runtimeFakeSaver.Get(id)
}
func (s *runtimeBackendContextSaver) PutContext(ctx context.Context, job *Job) error {
	s.putCalls.Add(1)
	if s.put != nil {
		return s.put(ctx, job)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.runtimeFakeSaver.Put(job)
}
func (s *runtimeBackendContextSaver) DeleteContext(ctx context.Context, id string) error {
	s.deleteCalls.Add(1)
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.runtimeFakeSaver.Delete(id)
}

type runtimeBackendContextBroker struct {
	*runtimeFakeBroker
	push             func(context.Context, string, string) error
	later            func(context.Context, string, string, int64) error
	pushCalls        atomic.Int64
	laterCalls       atomic.Int64
	legacyPushCalls  atomic.Int64
	legacyLaterCalls atomic.Int64
}

func (b *runtimeBackendContextBroker) Push(queue, id string) error {
	b.legacyPushCalls.Add(1)
	return b.runtimeFakeBroker.Push(queue, id)
}
func (b *runtimeBackendContextBroker) Later(queue, id string, delay int64) error {
	b.legacyLaterCalls.Add(1)
	return b.runtimeFakeBroker.Later(queue, id, delay)
}
func (b *runtimeBackendContextBroker) PushContext(ctx context.Context, queue, id string) error {
	b.pushCalls.Add(1)
	if b.push != nil {
		return b.push(ctx, queue, id)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return b.runtimeFakeBroker.Push(queue, id)
}
func (b *runtimeBackendContextBroker) LaterContext(ctx context.Context, queue, id string, delay int64) error {
	b.laterCalls.Add(1)
	if b.later != nil {
		return b.later(ctx, queue, id, delay)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return b.runtimeFakeBroker.Later(queue, id, delay)
}

func runtimeBackendReservation() Reservation {
	return Reservation{ID: "job", Queue: "jobs", Token: "claim-token", ExpiresAt: time.Now().Add(time.Minute)}
}

func runReservationWorker(t *testing.T, b Broker, s Saver, reservations ...Reservation) {
	t.Helper()
	w, err := newWorker(t.Name(), b, s, "jobs")
	if err != nil {
		t.Fatal(err)
	}
	jobs := make(chan Reservation, len(reservations))
	for _, reservation := range reservations {
		jobs <- reservation
	}
	close(jobs)
	var monitor sync.WaitGroup
	w.workReservations(jobs, &monitor)
	waitRuntimeMonitor(t, &monitor)
}

type runtimeBackendUnleasedAtomicBroker struct {
	*runtimeFakeBroker
	coordinator AtomicBackend
}

func (b *runtimeBackendUnleasedAtomicBroker) AtomicWith(Saver) AtomicBackend {
	return b.coordinator
}

func TestWorkerUnleasedAtomicCapabilityKeepsLegacyCompletion(t *testing.T) {
	job := &Job{ID: "job", Queue: "jobs", Payload: Payload{Class: t.Name()}}
	RegisterWorkers(job.Payload.Class, func(...interface{}) error { return nil })
	s := &runtimeBackendContextSaver{runtimeFakeSaver: newRuntimeSaver(nil, job)}
	coordinator := &runtimeBackendAtomic{}
	b := &runtimeBackendUnleasedAtomicBroker{runtimeFakeBroker: newRuntimeBroker(nil), coordinator: coordinator}
	runRuntimeWorker(t, b, s, job.ID)
	if s.getCalls.Load() != 1 || s.putCalls.Load() != 1 || s.legacyGetCalls.Load() != 1 || s.legacyPutCalls.Load() != 1 {
		t.Fatal("worker bypassed Saver.Get/Put dispatch")
	}
	if coordinator.finishCalls.Load() != 0 || len(b.deleted) != 1 || len(b.released) != 0 {
		t.Fatal("unleased broker attempted atomic Finish with an ID-only reservation")
	}
}

func TestWorkerAtomicFinishSchedulingAndNoFallback(t *testing.T) {
	for _, tc := range []struct {
		name            string
		period          int64
		initialFailures int64
		fails           bool
		panic           bool
		missing         bool
		finishErr       error
		completion      Completion
	}{
		{name: "success"},
		{name: "success after failure", initialFailures: 2},
		{name: "failure", fails: true, completion: Completion{Reschedule: true, Delay: 300}},
		{name: "last permitted failure", fails: true, initialFailures: 2},
		{name: "missing handler", missing: true, completion: Completion{Reschedule: true, Delay: 300}},
		{name: "panic", panic: true, completion: Completion{Reschedule: true, Delay: 300}},
		{name: "periodic success", period: 42, completion: Completion{Reschedule: true, Delay: 42}},
		{name: "periodic failure", period: 42, fails: true, completion: Completion{Reschedule: true, Delay: 42}},
		{name: "lease lost", finishErr: ErrLeaseLost},
		{name: "transaction failure", finishErr: errors.New("commit failed")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := &Job{ID: "job", Queue: "jobs", Period: tc.period, Retry: 3, Payload: Payload{Class: t.Name()}, State: State{Retries: tc.initialFailures}}
			if !tc.missing {
				RegisterWorkers(job.Payload.Class, func(...interface{}) error {
					if tc.panic {
						panic("handler panic")
					}
					if tc.fails {
						return errors.New("handler failed")
					}
					return nil
				})
			}
			s := &runtimeBackendContextSaver{runtimeFakeSaver: newRuntimeSaver(nil, job)}
			lease := &runtimeBackendLeaseBroker{runtimeFakeBroker: newRuntimeBroker(nil)}
			reservation := runtimeBackendReservation()
			coordinator := &runtimeBackendAtomic{finish: func(ctx context.Context, got Reservation, saved *Job, completion Completion) error {
				if ctx.Err() != nil || got != reservation || completion != tc.completion {
					t.Errorf("Finish = ctx error %v, reservation %+v, completion %+v; want %+v, %+v", ctx.Err(), got, completion, reservation, tc.completion)
				}
				if (tc.fails || tc.panic || tc.missing) && (saved.State.Retries != tc.initialFailures+1 || saved.State.RunTimes != 0) {
					t.Errorf("failed state = %+v", saved.State)
				}
				if !tc.fails && !tc.panic && !tc.missing && (saved.State.Retries != 0 || saved.State.RunTimes != 1) {
					t.Errorf("successful state = %+v", saved.State)
				}
				return tc.finishErr
			}}
			b := &runtimeBackendAtomicBroker{runtimeBackendLeaseBroker: lease, pairedSaver: s, coordinator: coordinator}
			runReservationWorker(t, b, s, reservation)
			if coordinator.finishCalls.Load() != 1 || s.getCalls.Load() != 1 || s.putCalls.Load() != 0 || s.legacyGetCalls.Load() != 1 || s.legacyPutCalls.Load() != 0 {
				t.Fatalf("atomic path bypassed: finish=%d get=%d put=%d legacyGet=%d legacyPut=%d", coordinator.finishCalls.Load(), s.getCalls.Load(), s.putCalls.Load(), s.legacyGetCalls.Load(), s.legacyPutCalls.Load())
			}
			if lease.legacyCalls.Load() != 0 || lease.ackCalls.Load() != 0 || lease.releaseCalls.Load() != 0 {
				t.Fatal("atomic Finish fell back to separate or ID-only transitions")
			}
			if s.saved(job.ID).State != job.State {
				t.Fatal("runtime mutated the stored job without a successful atomic Finish")
			}
		})
	}
}

func TestWorkerMixedLeaseBackendsSaveBeforeTransition(t *testing.T) {
	for _, tc := range []struct {
		name          string
		period        int64
		putErr        error
		transitionErr error
		legacySaver   bool
	}{
		{name: "ack"},
		{name: "release", period: 17},
		{name: "failed save", putErr: errors.New("save failed")},
		{name: "lost lease", transitionErr: ErrLeaseLost},
		{name: "legacy saver", legacySaver: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events := &runtimeEvents{}
			job := &Job{ID: "job", Queue: "jobs", Period: tc.period, Payload: Payload{Class: t.Name()}}
			RegisterWorkers(job.Payload.Class, func(...interface{}) error { return nil })
			stored := newRuntimeSaver(events, job)
			stored.putErr = tc.putErr
			contextual := &runtimeBackendContextSaver{runtimeFakeSaver: stored}
			var saver Saver = contextual
			if tc.legacySaver {
				saver = stored
			}
			reservation := runtimeBackendReservation()
			lease := &runtimeBackendLeaseBroker{runtimeFakeBroker: newRuntimeBroker(events)}
			lease.ackLease = func(ctx context.Context, got Reservation) error {
				if ctx.Err() != nil || got != reservation {
					t.Errorf("AckLease = %+v, ctx %v", got, ctx.Err())
				}
				events.add("lease.ack")
				return tc.transitionErr
			}
			lease.releaseLease = func(ctx context.Context, got Reservation, delay int64) error {
				if ctx.Err() != nil || got != reservation || delay != tc.period {
					t.Errorf("ReleaseLease = %+v, delay %d, ctx %v", got, delay, ctx.Err())
				}
				events.add("lease.release")
				return tc.transitionErr
			}
			// A different saver view must not opt this pair into transactions.
			atomic := &runtimeBackendAtomic{}
			b := &runtimeBackendAtomicBroker{runtimeBackendLeaseBroker: lease, pairedSaver: newRuntimeSaver(nil), coordinator: atomic}
			runReservationWorker(t, b, saver, reservation)
			want := []string{"saver.get:job", "saver.put:job"}
			if tc.putErr == nil {
				if tc.period > 0 {
					want = append(want, "lease.release")
				} else {
					want = append(want, "lease.ack")
				}
			}
			if got := events.snapshot(); !reflect.DeepEqual(got, want) {
				t.Fatalf("mixed backend operations = %v, want %v", got, want)
			}
			if lease.legacyCalls.Load() != 0 || atomic.finishCalls.Load() != 0 {
				t.Fatal("mixed backend used an ID-only or unrelated atomic transition")
			}
			if !tc.legacySaver && (contextual.getCalls.Load() != 1 || contextual.putCalls.Load() != 1 || contextual.legacyGetCalls.Load() != 1 || contextual.legacyPutCalls.Load() != 1) {
				t.Fatal("mixed-backend worker bypassed Saver.Get/Put dispatch")
			}
		})
	}
}

func TestWorkerExhaustedLeaseOnlyAcknowledges(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "lease lost"}[lost], func(t *testing.T) {
			job := &Job{ID: "job", Queue: "jobs", Retry: 1, State: State{Retries: 1}, Payload: Payload{Class: t.Name()}}
			RegisterWorkers(job.Payload.Class, func(...interface{}) error { t.Error("exhausted handler ran"); return nil })
			s := &runtimeBackendContextSaver{runtimeFakeSaver: newRuntimeSaver(nil, job)}
			reservation := runtimeBackendReservation()
			lease := &runtimeBackendLeaseBroker{runtimeFakeBroker: newRuntimeBroker(nil), ackLease: func(ctx context.Context, got Reservation) error {
				if ctx.Err() != nil || got != reservation {
					t.Errorf("AckLease = %+v, ctx %v", got, ctx.Err())
				}
				if lost {
					return ErrLeaseLost
				}
				return nil
			}}
			atomic := &runtimeBackendAtomic{}
			b := &runtimeBackendAtomicBroker{runtimeBackendLeaseBroker: lease, pairedSaver: s, coordinator: atomic}
			runReservationWorker(t, b, s, reservation)
			if lease.ackCalls.Load() != 1 || lease.legacyCalls.Load() != 0 || s.putCalls.Load() != 0 || atomic.finishCalls.Load() != 0 {
				t.Fatal("exhausted job was persisted or acknowledged through an unsafe path")
			}
		})
	}
}

func TestWorkerLeaseReadFailureAndInvalidReservation(t *testing.T) {
	for _, tc := range []struct {
		name        string
		reservation Reservation
		readErr     error
	}{
		{name: "missing job", reservation: runtimeBackendReservation(), readErr: ErrJobNotFound},
		{name: "read error", reservation: runtimeBackendReservation(), readErr: errors.New("database unavailable")},
		{name: "missing token", reservation: Reservation{ID: "job", Queue: "jobs"}},
		{name: "wrong queue", reservation: Reservation{ID: "job", Queue: "another", Token: "token"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := &Job{ID: "job", Queue: "jobs", Payload: Payload{Class: t.Name()}}
			RegisterWorkers(job.Payload.Class, func(...interface{}) error { t.Error("invalid delivery executed"); return nil })
			stored := newRuntimeSaver(nil, job)
			stored.getErr = tc.readErr
			s := &runtimeBackendContextSaver{runtimeFakeSaver: stored}
			b := &runtimeBackendLeaseBroker{runtimeFakeBroker: newRuntimeBroker(nil)}
			runReservationWorker(t, b, s, tc.reservation)
			if b.ackCalls.Load() != 0 || b.releaseCalls.Load() != 0 || b.legacyCalls.Load() != 0 || s.putCalls.Load() != 0 {
				t.Fatal("invalid delivery changed persisted or reserved state")
			}
		})
	}
}

func TestRuntimeQuitCancelsLeaseReserve(t *testing.T) {
	Close()
	t.Cleanup(Close)
	entered, cancelled, release := make(chan struct{}), make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(release); Quit() })
	b := &runtimeBackendLeaseBroker{runtimeFakeBroker: newRuntimeBroker(nil), reserveLease: func(ctx context.Context, queue string, timeout int64) (Reservation, error) {
		if queue != "jobs" || timeout != 30 {
			t.Errorf("ReserveLease arguments = %q, %d", queue, timeout)
		}
		close(entered)
		select {
		case <-ctx.Done():
			close(cancelled)
			return Reservation{}, ctx.Err()
		case <-release:
			return Reservation{}, nil
		}
	}}
	s := newRuntimeSaver(nil)
	result := startTestRuntime(t, runtimeTestConfig(), b, s)
	waitRuntimeSignal(t, entered)
	Quit()
	waitRuntimeSignal(t, cancelled)
	waitRuntimeResult(t, result)
	if b.legacyCalls.Load() != 0 || b.reserveCalls.Load() != 1 {
		t.Fatal("lease polling used migration or ID-only reserve")
	}
}

func TestRuntimeQuitDrainsAtomicFinishAndPreservesToken(t *testing.T) {
	Close()
	finishEntered, releaseFinish := make(chan struct{}), make(chan struct{})
	polling, cancelled, abort := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(releaseFinish) }); close(abort); Close() })
	job := &Job{ID: "job", Queue: "jobs", Retry: 3, Payload: Payload{Class: t.Name()}}
	RegisterWorkers(job.Payload.Class, func(...interface{}) error {
		<-polling
		Quit()
		return nil
	})
	s := &runtimeBackendContextSaver{runtimeFakeSaver: newRuntimeSaver(nil, job)}
	reservation := runtimeBackendReservation()
	var claims atomic.Int64
	lease := &runtimeBackendLeaseBroker{runtimeFakeBroker: newRuntimeBroker(nil)}
	lease.reserveLease = func(ctx context.Context, _ string, _ int64) (Reservation, error) {
		if claims.Add(1) == 1 {
			return reservation, nil
		}
		close(polling)
		select {
		case <-ctx.Done():
			close(cancelled)
			return Reservation{}, ctx.Err()
		case <-abort:
			return Reservation{}, nil
		}
	}
	coordinator := &runtimeBackendAtomic{finish: func(ctx context.Context, got Reservation, saved *Job, completion Completion) error {
		if ctx.Err() != nil || got != reservation || saved.State.RunTimes != 1 || completion != (Completion{}) {
			t.Errorf("Finish after Quit: ctx %v, reservation %+v, state %+v, completion %+v", ctx.Err(), got, saved.State, completion)
		}
		close(finishEntered)
		<-releaseFinish
		return ctx.Err()
	}}
	b := &runtimeBackendAtomicBroker{runtimeBackendLeaseBroker: lease, pairedSaver: s, coordinator: coordinator}
	result := startTestRuntime(t, runtimeTestConfig(), b, s)
	waitRuntimeSignal(t, finishEntered)
	waitRuntimeSignal(t, cancelled)
	closed := make(chan struct{})
	go func() { Close(); close(closed) }()
	select {
	case <-closed:
		t.Fatal("Close returned before atomic Finish completed")
	case <-time.After(25 * time.Millisecond):
	}
	if _, closes, _ := lease.counts(); closes != 0 {
		t.Fatal("broker closed during atomic Finish")
	}
	releaseOnce.Do(func() { close(releaseFinish) })
	waitRuntimeResult(t, result)
	waitRuntimeSignal(t, closed)
	if coordinator.finishCalls.Load() != 1 || s.getCalls.Load() != 1 || s.putCalls.Load() != 0 || lease.legacyCalls.Load() != 0 || lease.ackCalls.Load() != 0 {
		t.Fatal("runtime discarded the reservation token or bypassed atomic completion")
	}
}

func TestRuntimeQuitDoesNotCancelActiveContextReadOrWrite(t *testing.T) {
	Close()
	reading, releaseRead, abort := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(releaseRead) }); close(abort); Close() })
	job := &Job{ID: "job", Queue: "jobs", Payload: Payload{Class: t.Name()}}
	var handled atomic.Int64
	RegisterWorkers(job.Payload.Class, func(...interface{}) error { handled.Add(1); return nil })
	stored := newRuntimeSaver(nil, job)
	s := &runtimeBackendContextSaver{runtimeFakeSaver: stored, get: func(ctx context.Context, id string) (*Job, error) {
		close(reading)
		<-releaseRead
		if ctx.Err() != nil {
			t.Errorf("Quit cancelled in-flight GetContext: %v", ctx.Err())
			return nil, ctx.Err()
		}
		return stored.Get(id)
	}}
	reservation := runtimeBackendReservation()
	var claims atomic.Int64
	b := &runtimeBackendLeaseBroker{runtimeFakeBroker: newRuntimeBroker(nil), reserveLease: func(ctx context.Context, _ string, _ int64) (Reservation, error) {
		if claims.Add(1) == 1 {
			return reservation, nil
		}
		select {
		case <-ctx.Done():
			return Reservation{}, ctx.Err()
		case <-abort:
			return Reservation{}, nil
		}
	}}
	result := startTestRuntime(t, runtimeTestConfig(), b, s)
	waitRuntimeSignal(t, reading)
	Quit()
	releaseOnce.Do(func() { close(releaseRead) })
	waitRuntimeResult(t, result)
	if handled.Load() != 1 || s.putCalls.Load() != 1 || b.ackCalls.Load() != 1 || stored.saved(job.ID).State.RunTimes != 1 {
		t.Fatal("Quit prevented an in-flight delivery from finishing")
	}
}

func TestPollerLeaseErrorsNeverFallBackToLegacy(t *testing.T) {
	for _, tc := range []struct {
		name        string
		reservation Reservation
		err         error
	}{
		{name: "lease error", reservation: runtimeBackendReservation(), err: ErrLeaseLost},
		{name: "empty token", reservation: Reservation{ID: "job", Queue: "jobs"}},
		{name: "wrong queue", reservation: Reservation{ID: "job", Queue: "another", Token: "token"}},
		{name: "empty queue"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			quit, entered := make(chan struct{}), make(chan struct{})
			var quitOnce sync.Once
			t.Cleanup(func() { quitOnce.Do(func() { close(quit) }) })
			b := &runtimeBackendLeaseBroker{runtimeFakeBroker: newRuntimeBroker(nil), reserveLease: func(context.Context, string, int64) (Reservation, error) {
				close(entered)
				return tc.reservation, tc.err
			}}
			p, err := newPoller(b, quit)
			if err != nil {
				t.Fatal(err)
			}
			jobs := make(chan Reservation, 1)
			var monitor sync.WaitGroup
			p.pollReservations(jobs, "jobs", 30, time.Hour, &monitor)
			waitRuntimeSignal(t, entered)
			quitOnce.Do(func() { close(quit) })
			waitRuntimeMonitor(t, &monitor)
			if len(jobs) != 0 || b.legacyCalls.Load() != 0 || b.reserveCalls.Load() != 1 {
				t.Fatal("invalid or empty lease response caused delivery or ID-only fallback")
			}
		})
	}
}
