package linda

import (
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"
	"time"
)

type runtimeEvents struct {
	mu      sync.Mutex
	entries []string
}

func (e *runtimeEvents) add(entry string) {
	if e == nil {
		return
	}
	e.mu.Lock()
	e.entries = append(e.entries, entry)
	e.mu.Unlock()
}

func (e *runtimeEvents) snapshot() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.entries...)
}

type runtimeAction struct {
	queue string
	id    string
	delay int64
}

type runtimeReservation struct {
	queue   string
	timeout int64
}

type runtimeFakeBroker struct {
	mu              sync.Mutex
	events          *runtimeEvents
	ready           []string
	reserved        map[string]bool
	delayed         map[string]int64
	deleted         []runtimeAction
	released        []runtimeAction
	reservations    []runtimeReservation
	reserveErr      error
	deleteErr       error
	releaseErr      error
	reserveHook     func()
	migrateHook     func()
	closeHook       func()
	closed          bool
	closeCalls      int
	callsAfterClose int
}

func newRuntimeBroker(events *runtimeEvents, ids ...string) *runtimeFakeBroker {
	return &runtimeFakeBroker{
		events: events, ready: append([]string(nil), ids...),
		reserved: make(map[string]bool), delayed: make(map[string]int64),
	}
}

func (b *runtimeFakeBroker) Connect(string, time.Duration) error { return nil }

func (b *runtimeFakeBroker) Close() error {
	b.mu.Lock()
	b.closeCalls++
	b.closed = true
	hook := b.closeHook
	b.mu.Unlock()
	b.events.add("broker.close")
	if hook != nil {
		hook()
	}
	return nil
}

func (b *runtimeFakeBroker) MigrateExpiredJobs(string) {
	b.mu.Lock()
	if b.closed {
		b.callsAfterClose++
	}
	hook := b.migrateHook
	b.mu.Unlock()
	if hook != nil {
		hook()
	}
}

func (b *runtimeFakeBroker) Reserve(queue string, timeout int64) (string, error) {
	b.mu.Lock()
	if b.closed {
		b.callsAfterClose++
	}
	b.reservations = append(b.reservations, runtimeReservation{queue, timeout})
	hook := b.reserveHook
	b.mu.Unlock()
	if hook != nil {
		hook()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.reserveErr != nil {
		return "", b.reserveErr
	}
	if len(b.ready) == 0 {
		return "", nil
	}
	id := b.ready[0]
	b.ready = b.ready[1:]
	b.reserved[id] = true
	return id, nil
}

func (b *runtimeFakeBroker) Delete(queue, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		b.callsAfterClose++
	}
	b.events.add("broker.delete:" + id)
	b.deleted = append(b.deleted, runtimeAction{queue: queue, id: id})
	if b.deleteErr != nil {
		return b.deleteErr
	}
	delete(b.reserved, id)
	return nil
}

func (b *runtimeFakeBroker) Release(queue, id string, delay int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		b.callsAfterClose++
	}
	b.events.add("broker.release:" + id)
	b.released = append(b.released, runtimeAction{queue, id, delay})
	if b.releaseErr != nil {
		return b.releaseErr
	}
	delete(b.reserved, id)
	b.delayed[id] = delay
	return nil
}

func (b *runtimeFakeBroker) Push(_ string, id string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.ready = append(b.ready, id)
	return nil
}

func (b *runtimeFakeBroker) Later(_ string, id string, delay int64) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.delayed[id] = delay
	return nil
}

func (b *runtimeFakeBroker) counts() (int, int, int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.reservations), b.closeCalls, b.callsAfterClose
}

type runtimeFakeSaver struct {
	mu              sync.Mutex
	events          *runtimeEvents
	jobs            map[string]*Job
	getErr          error
	putErr          error
	returnPointer   bool
	putCalls        int
	closeCalls      int
	closed          bool
	callsAfterClose int
}

func runtimeCopyJob(job *Job) *Job {
	if job == nil {
		return nil
	}
	copy := *job
	copy.Payload.Args = append([]interface{}(nil), job.Payload.Args...)
	return &copy
}

func newRuntimeSaver(events *runtimeEvents, jobs ...*Job) *runtimeFakeSaver {
	s := &runtimeFakeSaver{events: events, jobs: make(map[string]*Job)}
	for _, job := range jobs {
		s.jobs[job.ID] = runtimeCopyJob(job)
	}
	return s
}

func (s *runtimeFakeSaver) Connect(string, time.Duration) error { return nil }

func (s *runtimeFakeSaver) Close() error {
	s.mu.Lock()
	s.closeCalls++
	s.closed = true
	s.mu.Unlock()
	s.events.add("saver.close")
	return nil
}

func (s *runtimeFakeSaver) Get(id string) (*Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		s.callsAfterClose++
	}
	s.events.add("saver.get:" + id)
	if s.getErr != nil {
		return nil, s.getErr
	}
	if s.returnPointer {
		return s.jobs[id], nil
	}
	return runtimeCopyJob(s.jobs[id]), nil
}

func (s *runtimeFakeSaver) Put(job *Job) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		s.callsAfterClose++
	}
	s.events.add("saver.put:" + job.ID)
	s.putCalls++
	if s.putErr != nil {
		return s.putErr
	}
	s.jobs[job.ID] = runtimeCopyJob(job)
	return nil
}

func (s *runtimeFakeSaver) Delete(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.jobs, id)
	return nil
}

func (s *runtimeFakeSaver) saved(id string) *Job {
	s.mu.Lock()
	defer s.mu.Unlock()
	return runtimeCopyJob(s.jobs[id])
}

func (s *runtimeFakeSaver) counts() (int, int, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.putCalls, s.closeCalls, s.callsAfterClose
}

func runRuntimeWorker(t *testing.T, b Broker, s Saver, ids ...string) {
	t.Helper()
	w, err := newWorker(t.Name(), b, s, "jobs")
	if err != nil {
		t.Fatal(err)
	}
	jobIDs := make(chan string, len(ids))
	for _, id := range ids {
		jobIDs <- id
	}
	close(jobIDs)
	var monitor sync.WaitGroup
	w.work(jobIDs, &monitor)
	monitor.Wait()
}

func TestWorkerExecutionAndScheduling(t *testing.T) {
	success := workerFunc(func(...interface{}) error { return nil })
	failure := workerFunc(func(...interface{}) error { return errors.New("handler failed") })
	panicking := workerFunc(func(...interface{}) error { panic("handler panic") })
	tests := []struct {
		name       string
		handler    workerFunc
		period     int64
		retryLimit int64
		failures   int64
		wantFailed int64
		wantRuns   int64
		wantDelay  int64
	}{
		{name: "successful one-shot", handler: success, retryLimit: 3, wantRuns: 1},
		{name: "success after failure", handler: success, retryLimit: 3, failures: 2, wantRuns: 1},
		{name: "error retries", handler: failure, retryLimit: 3, wantFailed: 1, wantDelay: 300},
		{name: "panic retries", handler: panicking, retryLimit: 3, failures: 1, wantFailed: 2, wantDelay: 300},
		{name: "missing handler retries", retryLimit: 3, wantFailed: 1, wantDelay: 300},
		{name: "retry threshold reached", handler: failure, retryLimit: 3, failures: 2, wantFailed: 3},
		{name: "no retry budget", handler: failure, wantFailed: 1},
		{name: "missing handler exhausted", retryLimit: 1, wantFailed: 1},
		{name: "periodic success", handler: success, period: 42, retryLimit: 3, failures: 2, wantRuns: 1, wantDelay: 42},
		{name: "periodic error", handler: failure, period: 42, retryLimit: 1, failures: 2, wantFailed: 3, wantDelay: 42},
		{name: "periodic panic", handler: panicking, period: 42, retryLimit: 1, wantFailed: 1, wantDelay: 42},
		{name: "periodic missing handler", period: 42, wantFailed: 1, wantDelay: 42},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lastRun := time.Unix(123, 0)
			job := &Job{ID: "job", Queue: "jobs", Period: tt.period, Retry: tt.retryLimit,
				Payload: Payload{Class: t.Name(), Args: []interface{}{"argument"}},
				State:   State{RunTimes: 4, LastRunAt: lastRun, Retries: tt.failures}}
			if tt.handler != nil {
				RegisterWorkers(job.Payload.Class, func(args ...interface{}) error {
					if !reflect.DeepEqual(args, job.Payload.Args) {
						return fmt.Errorf("wrong arguments: %v", args)
					}
					return tt.handler(args...)
				})
			}
			events := &runtimeEvents{}
			b := newRuntimeBroker(events)
			b.reserved[job.ID] = true
			s := newRuntimeSaver(events, job)
			before := time.Now()
			runRuntimeWorker(t, b, s, job.ID)
			persisted := s.saved(job.ID)
			if persisted.State.Retries != tt.wantFailed || persisted.State.RunTimes != 4+tt.wantRuns {
				t.Fatalf("persisted state = %+v, want failures %d and runs %d", persisted.State, tt.wantFailed, 4+tt.wantRuns)
			}
			if tt.wantRuns == 1 {
				if persisted.State.LastRunAt.Before(before) || persisted.State.LastRunAt.After(time.Now()) {
					t.Fatalf("successful run time = %v", persisted.State.LastRunAt)
				}
			} else if !persisted.State.LastRunAt.Equal(lastRun) {
				t.Fatalf("failed attempt changed last successful run time: %v", persisted.State.LastRunAt)
			}
			wantEvents := []string{"saver.get:job", "saver.put:job"}
			if tt.wantDelay == 0 {
				wantEvents = append(wantEvents, "broker.delete:job")
				if len(b.deleted) != 1 || len(b.released) != 0 || b.deleted[0].queue != job.Queue {
					t.Fatalf("expected acknowledgment; deleted=%v released=%v", b.deleted, b.released)
				}
			} else {
				wantEvents = append(wantEvents, "broker.release:job")
				if len(b.deleted) != 0 || len(b.released) != 1 || b.released[0] != (runtimeAction{job.Queue, job.ID, tt.wantDelay}) || b.delayed[job.ID] != tt.wantDelay {
					t.Fatalf("expected delay %d; deleted=%v released=%v delayed=%v", tt.wantDelay, b.deleted, b.released, b.delayed)
				}
			}
			if b.reserved[job.ID] {
				t.Fatal("successful broker transition left the job reserved")
			}
			if got := events.snapshot(); !reflect.DeepEqual(got, wantEvents) {
				t.Fatalf("operation order = %v, want %v", got, wantEvents)
			}
		})
	}
}

func TestWorkerExhaustedRetryOnlyAcknowledgesRedelivery(t *testing.T) {
	for _, limit := range []int64{0, 1, 3} {
		t.Run(fmt.Sprintf("retry=%d", limit), func(t *testing.T) {
			job := &Job{ID: "job", Queue: "jobs", Retry: limit, Payload: Payload{Class: t.Name()}}
			if limit > 1 {
				job.State.Retries = limit - 1
			}
			calls := 0
			RegisterWorkers(job.Payload.Class, func(...interface{}) error {
				calls++
				return errors.New("handler failed")
			})
			events := &runtimeEvents{}
			b := newRuntimeBroker(events)
			b.reserved[job.ID] = true
			b.deleteErr = errors.New("acknowledgment unavailable")
			s := newRuntimeSaver(events, job)
			runRuntimeWorker(t, b, s, job.ID)
			wantFailures := max(int64(1), limit)
			if calls != 1 || s.saved(job.ID).State.Retries != wantFailures || !b.reserved[job.ID] {
				t.Fatalf("failed acknowledgment: calls=%d state=%+v reserved=%v", calls, s.saved(job.ID).State, b.reserved)
			}

			// Simulate two timeout redeliveries. The first acknowledgment still
			// fails; the next succeeds, without spending another handler attempt.
			runRuntimeWorker(t, b, s, job.ID)
			if !b.reserved[job.ID] {
				t.Fatal("failed acknowledgment lost the reservation")
			}
			b.deleteErr = nil
			runRuntimeWorker(t, b, s, job.ID)
			if calls != 1 || s.saved(job.ID).State.Retries != wantFailures || s.putCalls != 1 {
				t.Fatalf("exhausted job ran again: calls=%d failures=%d puts=%d", calls, s.saved(job.ID).State.Retries, s.putCalls)
			}
			if b.reserved[job.ID] || len(b.deleted) != 3 || len(b.released) != 0 {
				t.Fatalf("redelivery was not acknowledged: reserved=%v deleted=%v released=%v", b.reserved, b.deleted, b.released)
			}
			wantEvents := []string{
				"saver.get:job", "saver.put:job", "broker.delete:job",
				"saver.get:job", "broker.delete:job",
				"saver.get:job", "broker.delete:job",
			}
			if got := events.snapshot(); !reflect.DeepEqual(got, wantEvents) {
				t.Fatalf("redelivery operations = %v, want %v", got, wantEvents)
			}
		})
	}
}

func TestWorkerPersistenceFailureLeavesReservation(t *testing.T) {
	for _, period := range []int64{0, 60} {
		for _, failed := range []bool{false, true} {
			t.Run(fmt.Sprintf("period=%d/failed=%t", period, failed), func(t *testing.T) {
				job := &Job{ID: "job", Queue: "jobs", Period: period, Retry: 3, Payload: Payload{Class: t.Name()}}
				RegisterWorkers(job.Payload.Class, func(...interface{}) error {
					if failed {
						return errors.New("handler failed")
					}
					return nil
				})
				events := &runtimeEvents{}
				b := newRuntimeBroker(events)
				b.reserved[job.ID] = true
				s := newRuntimeSaver(events, job)
				s.putErr = errors.New("persistence unavailable")
				s.returnPointer = true
				runRuntimeWorker(t, b, s, job.ID)
				if len(b.deleted) != 0 || len(b.released) != 0 || !b.reserved[job.ID] {
					t.Fatalf("persistence failure changed broker state: deleted=%v released=%v reserved=%v", b.deleted, b.released, b.reserved)
				}
				if got := s.saved(job.ID); !reflect.DeepEqual(got, job) {
					t.Fatalf("failed Put changed saved job: %+v", got)
				}
				if got := events.snapshot(); !reflect.DeepEqual(got, []string{"saver.get:job", "saver.put:job"}) {
					t.Fatalf("operation order = %v", got)
				}
			})
		}
	}
}

func TestWorkerReadFailureLeavesReservation(t *testing.T) {
	for _, getErr := range []error{nil, errors.New("read unavailable")} {
		t.Run(fmt.Sprint(getErr), func(t *testing.T) {
			events := &runtimeEvents{}
			b := newRuntimeBroker(events)
			b.reserved["missing"] = true
			s := newRuntimeSaver(events)
			s.getErr = getErr
			runRuntimeWorker(t, b, s, "missing")
			if !reflect.DeepEqual(events.snapshot(), []string{"saver.get:missing"}) || !b.reserved["missing"] {
				t.Fatalf("Get failure changed reservation: %v, reserved=%v", events.snapshot(), b.reserved)
			}
		})
	}
}

func TestWorkerBrokerFailureKeepsPersistedResult(t *testing.T) {
	for _, period := range []int64{0, 60} {
		t.Run(fmt.Sprint(period), func(t *testing.T) {
			job := &Job{ID: "job", Queue: "jobs", Period: period, Payload: Payload{Class: t.Name()}}
			RegisterWorkers(job.Payload.Class, func(...interface{}) error { return nil })
			events := &runtimeEvents{}
			b := newRuntimeBroker(events)
			b.reserved[job.ID] = true
			b.deleteErr, b.releaseErr = errors.New("delete failed"), errors.New("release failed")
			s := newRuntimeSaver(events, job)
			runRuntimeWorker(t, b, s, job.ID)
			if s.saved(job.ID).State.RunTimes != 1 || !b.reserved[job.ID] {
				t.Fatalf("broker failure lost persisted result or reservation: %+v, %v", s.saved(job.ID).State, b.reserved)
			}
			order := events.snapshot()
			if len(order) != 3 || order[1] != "saver.put:job" {
				t.Fatalf("broker transition preceded persistence: %v", order)
			}
		})
	}
}

func TestWorkerContinuesAfterPanic(t *testing.T) {
	panicJob := &Job{ID: "panic", Queue: "jobs", Retry: 3, Payload: Payload{Class: t.Name() + "/panic"}}
	nextJob := &Job{ID: "next", Queue: "jobs", Payload: Payload{Class: t.Name() + "/success"}}
	RegisterWorkers(panicJob.Payload.Class, func(...interface{}) error { panic("panic") })
	RegisterWorkers(nextJob.Payload.Class, func(...interface{}) error { return nil })
	b := newRuntimeBroker(nil)
	s := newRuntimeSaver(nil, panicJob, nextJob)
	runRuntimeWorker(t, b, s, panicJob.ID, nextJob.ID)
	if s.saved(panicJob.ID).State.Retries != 1 || s.saved(nextJob.ID).State.RunTimes != 1 {
		t.Fatalf("worker did not recover and continue: panic=%+v next=%+v", s.saved(panicJob.ID).State, s.saved(nextJob.ID).State)
	}
}

func TestWorkerRejectsMismatchedSavedJob(t *testing.T) {
	for _, mismatch := range []string{"id", "queue"} {
		t.Run(mismatch, func(t *testing.T) {
			job := &Job{ID: "reserved", Queue: "jobs", Payload: Payload{Class: t.Name()}}
			if mismatch == "id" {
				job.ID = "another-job"
			} else {
				job.Queue = "another-queue"
			}
			called := false
			RegisterWorkers(job.Payload.Class, func(...interface{}) error { called = true; return nil })
			events := &runtimeEvents{}
			b := newRuntimeBroker(events)
			b.reserved["reserved"] = true
			s := newRuntimeSaver(events)
			s.jobs["reserved"] = job
			runRuntimeWorker(t, b, s, "reserved")
			if called || !b.reserved["reserved"] || !reflect.DeepEqual(events.snapshot(), []string{"saver.get:reserved"}) {
				t.Fatalf("mismatched job executed or changed reservation: called=%t reserved=%v events=%v", called, b.reserved, events.snapshot())
			}
		})
	}
}

// The benchmark measures dispatch, registry lookup, execution, persistence and
// acknowledgment for a fast handler without network or unbounded event logs.
type runtimeBenchmarkBroker struct{ runtimeFakeBroker }

func (*runtimeBenchmarkBroker) Delete(string, string) error { return nil }

type runtimeBenchmarkSaver struct {
	runtimeFakeSaver
	job Job
}

func (s *runtimeBenchmarkSaver) Get(string) (*Job, error) { return &s.job, nil }
func (s *runtimeBenchmarkSaver) Put(job *Job) error       { s.job = *job; return nil }

func BenchmarkWorkerOneShot(b *testing.B) {
	RegisterWorkers(b.Name(), func(...interface{}) error { return nil })
	broker := &runtimeBenchmarkBroker{}
	saver := &runtimeBenchmarkSaver{job: Job{ID: "job", Queue: "jobs", Retry: 3, Payload: Payload{Class: b.Name()}}}
	w, err := newWorker("benchmark", broker, saver, "jobs")
	if err != nil {
		b.Fatal(err)
	}
	ids := make(chan string, 64)
	var monitor sync.WaitGroup
	w.work(ids, &monitor)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		ids <- "job"
	}
	close(ids)
	monitor.Wait()
	b.StopTimer()
	b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "jobs/s")
}
