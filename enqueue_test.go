package linda

import (
	"context"
	"errors"
	"math"
	"reflect"
	"testing"
	"time"
)

func TestEnqueueAtomicSelectionAndNoFallback(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "success"},
		{name: "existing job", err: ErrJobExists},
		{name: "transaction failure", err: errors.New("commit failed")},
		{name: "cancelled operation", err: context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			job := &Job{ID: "atomic-job", Queue: "jobs", Retry: 3}
			s := &runtimeBackendContextSaver{runtimeFakeSaver: newRuntimeSaver(nil)}
			coordinator := &runtimeBackendAtomic{enqueue: func(got context.Context, saved *Job, delay int64) error {
				if got != ctx || saved != job || delay != 17 {
					t.Errorf("atomic Enqueue = context %v, job %p, delay %d", got, saved, delay)
				}
				return tc.err
			}}
			b := &runtimeBackendAtomicBroker{
				runtimeBackendLeaseBroker: &runtimeBackendLeaseBroker{runtimeFakeBroker: newRuntimeBroker(nil)},
				pairedSaver:               s, coordinator: coordinator,
			}
			if err := Enqueue(ctx, b, s, job, 17); !errors.Is(err, tc.err) {
				t.Fatalf("Enqueue error = %v, want %v", err, tc.err)
			}
			if coordinator.enqueueCalls.Load() != 1 || s.putCalls.Load() != 0 || s.legacyPutCalls.Load() != 0 || s.saved(job.ID) != nil || len(b.ready) != 0 || len(b.delayed) != 0 {
				t.Fatal("atomic enqueue was bypassed or followed by a non-atomic fallback")
			}
		})
	}
}

func TestEnqueueFallbackCapabilities(t *testing.T) {
	for _, tc := range []struct {
		name          string
		contextSaver  bool
		contextBroker bool
		delay         int64
		period        int64
	}{
		{name: "both legacy"},
		{name: "context saver", contextSaver: true},
		{name: "context broker", contextBroker: true},
		{name: "both context", contextSaver: true, contextBroker: true},
		{name: "delayed legacy", delay: 17},
		{name: "delayed context", contextSaver: true, contextBroker: true, delay: 17},
		{name: "maximum supported seconds", contextSaver: true, contextBroker: true, delay: math.MaxInt64 / int64(time.Second), period: math.MaxInt64 / int64(time.Second)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job := &Job{ID: "任务-📨", Queue: "jobs", Period: tc.period, Retry: 3}
			stored := newRuntimeSaver(nil)
			queued := newRuntimeBroker(nil)
			contextualSaver := &runtimeBackendContextSaver{runtimeFakeSaver: stored}
			contextualBroker := &runtimeBackendContextBroker{runtimeFakeBroker: queued}
			var saver Saver = stored
			var broker Broker = queued
			if tc.contextSaver {
				saver = contextualSaver
			}
			if tc.contextBroker {
				broker = contextualBroker
			}
			if err := Enqueue(context.Background(), broker, saver, job, tc.delay); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(stored.saved(job.ID), job) || stored.putCalls != 1 {
				t.Fatal("enqueue did not save exactly one job")
			}
			if tc.delay == 0 {
				if !reflect.DeepEqual(queued.ready, []string{job.ID}) || len(queued.delayed) != 0 {
					t.Fatalf("immediate enqueue = ready %v, delayed %v", queued.ready, queued.delayed)
				}
			} else if queued.delayed[job.ID] != tc.delay || len(queued.ready) != 0 {
				t.Fatalf("delayed enqueue = ready %v, delayed %v", queued.ready, queued.delayed)
			}
			if tc.contextSaver && (contextualSaver.putCalls.Load() != 1 || contextualSaver.legacyPutCalls.Load() != 0) {
				t.Fatal("enqueue bypassed context-aware saving")
			}
			if tc.contextBroker {
				if contextualBroker.pushCalls.Load()+contextualBroker.laterCalls.Load() != 1 || contextualBroker.legacyPushCalls.Load()+contextualBroker.legacyLaterCalls.Load() != 0 {
					t.Fatal("enqueue bypassed context-aware publishing")
				}
			}
		})
	}
}

func TestEnqueueFallbackErrorsAndCancellation(t *testing.T) {
	for _, tc := range []struct {
		name            string
		putErr          error
		publishErr      error
		cancelAfterSave bool
		delay           int64
	}{
		{name: "failed save", putErr: errors.New("save failed")},
		{name: "failed push", publishErr: errors.New("push failed")},
		{name: "failed later", publishErr: errors.New("later failed"), delay: 17},
		{name: "cancel after save", cancelAfterSave: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			job := &Job{ID: "job", Queue: "jobs"}
			stored := newRuntimeSaver(nil)
			stored.putErr = tc.putErr
			var operations []string
			s := &runtimeBackendContextSaver{runtimeFakeSaver: stored, put: func(got context.Context, saved *Job) error {
				if got != ctx {
					t.Error("PutContext did not receive the caller context")
				}
				operations = append(operations, "save")
				err := stored.Put(saved)
				if tc.cancelAfterSave {
					cancel()
				}
				return err
			}}
			b := &runtimeBackendContextBroker{runtimeFakeBroker: newRuntimeBroker(nil)}
			publish := func(got context.Context, queue, id string) error {
				if got != ctx || queue != job.Queue || id != job.ID {
					t.Error("publish did not receive the caller context and job identity")
				}
				operations = append(operations, "publish")
				return tc.publishErr
			}
			b.push = publish
			b.later = func(got context.Context, queue, id string, delay int64) error {
				if delay != tc.delay {
					t.Errorf("LaterContext delay = %d, want %d", delay, tc.delay)
				}
				return publish(got, queue, id)
			}
			wantErr := tc.publishErr
			wantOperations := []string{"save", "publish"}
			if tc.putErr != nil {
				wantErr, wantOperations = tc.putErr, []string{"save"}
			}
			if tc.cancelAfterSave {
				wantErr, wantOperations = context.Canceled, []string{"save"}
			}
			if err := Enqueue(ctx, b, s, job, tc.delay); !errors.Is(err, wantErr) {
				t.Fatalf("Enqueue = %v, want %v", err, wantErr)
			}
			if !reflect.DeepEqual(operations, wantOperations) {
				t.Fatalf("operations = %v, want %v", operations, wantOperations)
			}
			if tc.putErr == nil && stored.saved(job.ID) == nil {
				t.Fatal("publishing failure rolled back the saver record")
			}
			if s.deleteCalls.Load() != 0 || s.legacyDelCalls.Load() != 0 {
				t.Fatal("enqueue attempted an unsafe saver rollback")
			}
		})
	}
}

func TestEnqueueValidationPreventsSideEffects(t *testing.T) {
	type invocation struct {
		ctx    context.Context
		broker Broker
		saver  Saver
		job    *Job
		delay  int64
	}
	for _, tc := range []struct {
		name   string
		change func(*invocation)
	}{
		{"nil context", func(i *invocation) { i.ctx = nil }},
		{"cancelled context", func(i *invocation) { ctx, cancel := context.WithCancel(i.ctx); cancel(); i.ctx = ctx }},
		{"nil broker", func(i *invocation) { i.broker = nil }},
		{"typed nil broker", func(i *invocation) { var b *runtimeFakeBroker; i.broker = b }},
		{"nil saver", func(i *invocation) { i.saver = nil }},
		{"typed nil saver", func(i *invocation) { var s *runtimeFakeSaver; i.saver = s }},
		{"nil job", func(i *invocation) { i.job = nil }},
		{"empty ID", func(i *invocation) { i.job.ID = "" }},
		{"empty queue", func(i *invocation) { i.job.Queue = "" }},
		{"blank queue", func(i *invocation) { i.job.Queue = " \t\n" }},
		{"invalid ID UTF-8", func(i *invocation) { i.job.ID = "id-\xff" }},
		{"invalid queue UTF-8", func(i *invocation) { i.job.Queue = "queue-\xff" }},
		{"NUL ID", func(i *invocation) { i.job.ID = "id-\x00" }},
		{"NUL queue", func(i *invocation) { i.job.Queue = "queue-\x00" }},
		{"negative period", func(i *invocation) { i.job.Period = -1 }},
		{"overflow period", func(i *invocation) { i.job.Period = math.MaxInt64/int64(time.Second) + 1 }},
		{"negative retry", func(i *invocation) { i.job.Retry = -1 }},
		{"negative delay", func(i *invocation) { i.delay = -1 }},
		{"duration overflow delay", func(i *invocation) { i.delay = math.MaxInt64/int64(time.Second) + 1 }},
		{"overflow delay", func(i *invocation) { i.delay = math.MaxInt64 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &runtimeBackendContextSaver{runtimeFakeSaver: newRuntimeSaver(nil)}
			b := &runtimeBackendContextBroker{runtimeFakeBroker: newRuntimeBroker(nil)}
			i := invocation{ctx: context.Background(), broker: b, saver: s, job: &Job{ID: "job", Queue: "jobs"}}
			tc.change(&i)
			if err := Enqueue(i.ctx, i.broker, i.saver, i.job, i.delay); err == nil {
				t.Fatal("invalid enqueue input was accepted")
			}
			if s.putCalls.Load() != 0 || s.legacyPutCalls.Load() != 0 || b.pushCalls.Load() != 0 || b.laterCalls.Load() != 0 || len(b.ready) != 0 || len(b.delayed) != 0 {
				t.Fatal("invalid input caused side effects")
			}
		})
	}
}

func TestEnqueueUnpairedAndTypedNilAtomicFallback(t *testing.T) {
	for _, typedNil := range []bool{false, true} {
		t.Run(map[bool]string{false: "unpaired saver", true: "typed nil coordinator"}[typedNil], func(t *testing.T) {
			s := &runtimeBackendContextSaver{runtimeFakeSaver: newRuntimeSaver(nil)}
			coordinator := &runtimeBackendAtomic{}
			b := &runtimeBackendAtomicBroker{
				runtimeBackendLeaseBroker: &runtimeBackendLeaseBroker{runtimeFakeBroker: newRuntimeBroker(nil)},
				pairedSaver:               newRuntimeSaver(nil), coordinator: coordinator,
			}
			if typedNil {
				var absent *runtimeBackendAtomic
				b.pairedSaver, b.coordinator = s, absent
			}
			job := &Job{ID: "job", Queue: "jobs"}
			if err := Enqueue(context.Background(), b, s, job, 0); err != nil {
				t.Fatal(err)
			}
			if s.putCalls.Load() != 1 || len(b.ready) != 1 || coordinator.enqueueCalls.Load() != 0 {
				t.Fatal("unavailable atomic capability prevented ordinary enqueue")
			}
		})
	}
}

func TestEnqueueCancelledAtomicRequestDoesNotReachBackend(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s := newRuntimeSaver(nil)
	coordinator := &runtimeBackendAtomic{}
	b := &runtimeBackendAtomicBroker{
		runtimeBackendLeaseBroker: &runtimeBackendLeaseBroker{runtimeFakeBroker: newRuntimeBroker(nil)},
		pairedSaver:               s, coordinator: coordinator,
	}
	if err := Enqueue(ctx, b, s, &Job{ID: "job", Queue: "jobs"}, 0); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled enqueue = %v", err)
	}
	if coordinator.enqueueCalls.Load() != 0 || s.putCalls != 0 {
		t.Fatal("cancelled request reached the backend")
	}
}
