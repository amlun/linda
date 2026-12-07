package linda

import "testing"

// Existing applications may embed RedisSaver for connection/lifecycle methods
// while overriding Get/Put for encryption, auditing or another persistence layer.
// Newly promoted context methods must not bypass those legacy overrides during
// worker execution.
type legacyEmbeddedRedisSaver struct {
	*RedisSaver
	stored   *runtimeFakeSaver
	getCalls int
}

func (s *legacyEmbeddedRedisSaver) Get(id string) (*Job, error) {
	s.getCalls++
	return s.stored.Get(id)
}
func (s *legacyEmbeddedRedisSaver) Put(job *Job) error { return s.stored.Put(job) }

var _ ContextSaver = (*legacyEmbeddedRedisSaver)(nil)

func TestWorkerPreservesEmbeddedRedisSaverOverrides(t *testing.T) {
	for _, mode := range []string{"legacy-broker", "lease-broker"} {
		t.Run(mode, func(t *testing.T) {
			job := &Job{ID: "job", Queue: "jobs", Payload: Payload{Class: t.Name()}}
			handled := 0
			RegisterWorkers(job.Payload.Class, func(...interface{}) error { handled++; return nil })
			stored := newRuntimeSaver(nil, job)
			// The embedded RedisSaver is intentionally disconnected: the
			// application's overrides own storage, as they did before context
			// methods were added to RedisSaver.
			saver := &legacyEmbeddedRedisSaver{RedisSaver: &RedisSaver{}, stored: stored}
			broker := newRuntimeBroker(nil)
			if mode == "lease-broker" {
				leased := &runtimeBackendLeaseBroker{runtimeFakeBroker: broker}
				runReservationWorker(t, leased, saver, runtimeBackendReservation())
				if leased.ackCalls.Load() != 1 || leased.legacyCalls.Load() != 0 {
					t.Fatal("wrapped saver delivery was not acknowledged through its lease")
				}
			} else {
				runRuntimeWorker(t, broker, saver, job.ID)
				if len(broker.deleted) != 1 {
					t.Fatal("wrapped saver delivery was not acknowledged")
				}
			}
			if handled != 1 || saver.getCalls != 1 || stored.putCalls != 1 || stored.saved(job.ID).State.RunTimes != 1 {
				t.Fatalf("legacy saver overrides bypassed: handler=%d get=%d put=%d state=%+v", handled, saver.getCalls, stored.putCalls, stored.saved(job.ID).State)
			}
		})
	}
}
