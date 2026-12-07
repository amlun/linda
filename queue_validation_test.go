package linda

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

var _ QueueValidator = (*RedisBroker)(nil)

func TestEnqueueRedisQueueValidationPreventsSavedJobChanges(t *testing.T) {
	for _, suffix := range []string{":reserved", ":delayed"} {
		for _, delay := range []int64{0, 17} {
			t.Run(fmt.Sprintf("%s/delay=%d", suffix, delay), func(t *testing.T) {
				// Validation must work without connecting, before calling a saver
				// from any backend or creating an orphan record.
				broker := &RedisBroker{}
				original := &Job{ID: "existing", Queue: "emails", Payload: Payload{Class: "original"}}
				saver := newRuntimeSaver(nil, original)
				for _, id := range []string{"new", original.ID} {
					job := &Job{ID: id, Queue: "emails" + suffix, Payload: Payload{Class: "replacement"}}
					if err := Enqueue(context.Background(), broker, saver, job, delay); err == nil || !strings.Contains(err.Error(), "must not end with") {
						t.Fatalf("Enqueue = %v; want reserved queue suffix error", err)
					}
				}
				if saver.putCalls != 0 || saver.saved("new") != nil || !reflect.DeepEqual(saver.saved(original.ID), original) {
					t.Fatal("invalid Redis queue created or overwrote saved data")
				}
			})
		}
	}
}

func TestRuntimeInitRejectsRedisQueueKeyCollisions(t *testing.T) {
	Close()
	t.Cleanup(Close)
	for _, queue := range []string{"emails:reserved", "emails:delayed", ":reserved", "nested:emails:delayed"} {
		t.Run(queue, func(t *testing.T) {
			saver := newRuntimeSaver(nil)
			config := runtimeTestConfig()
			config.Queue = queue
			if err := Init(config, &RedisBroker{}, saver); err == nil || !strings.Contains(err.Error(), "must not end with") {
				t.Fatalf("Init = %v; want reserved queue suffix error", err)
			}
			if err := Run(); !errors.Is(err, ErrNotInitialized) {
				t.Fatalf("invalid Init published a runtime: %v", err)
			}
			if _, closes, _ := saver.counts(); closes != 0 {
				t.Fatal("invalid Init took ownership of the saver")
			}
		})
	}
}

type queueValidatingAtomicBroker struct {
	*runtimeBackendAtomicBroker
	validateQueue func(string) error
}

func (b *queueValidatingAtomicBroker) ValidateQueue(queue string) error {
	return b.validateQueue(queue)
}

func TestEnqueueBrokerQueueValidationBeforeAtomicOrIndependentWrites(t *testing.T) {
	for _, atomic := range []bool{false, true} {
		t.Run(fmt.Sprintf("atomic=%t", atomic), func(t *testing.T) {
			for _, rejected := range []bool{false, true} {
				t.Run(fmt.Sprintf("rejected=%t", rejected), func(t *testing.T) {
					job := &Job{ID: "id", Queue: "jobs"}
					saver := &runtimeBackendContextSaver{runtimeFakeSaver: newRuntimeSaver(nil)}
					coordinator := &runtimeBackendAtomic{}
					validationErr := errors.New("backend queue validation failed")
					validationCalls := 0
					broker := &queueValidatingAtomicBroker{
						runtimeBackendAtomicBroker: &runtimeBackendAtomicBroker{
							runtimeBackendLeaseBroker: &runtimeBackendLeaseBroker{runtimeFakeBroker: newRuntimeBroker(nil)},
							coordinator:               coordinator,
						},
						validateQueue: func(queue string) error {
							validationCalls++
							if queue != job.Queue {
								t.Errorf("validated queue = %q; want %q", queue, job.Queue)
							}
							if rejected {
								return validationErr
							}
							return nil
						},
					}
					if atomic {
						broker.pairedSaver = saver
					}
					err := Enqueue(context.Background(), broker, saver, job, 0)
					if validationCalls != 1 {
						t.Fatalf("validation calls = %d; want 1", validationCalls)
					}
					if rejected {
						if !errors.Is(err, validationErr) || coordinator.enqueueCalls.Load() != 0 || saver.putCalls.Load() != 0 || len(broker.ready) != 0 {
							t.Fatalf("rejected queue reached a write: error=%v atomic=%d put=%d ready=%v", err, coordinator.enqueueCalls.Load(), saver.putCalls.Load(), broker.ready)
						}
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					if atomic {
						if coordinator.enqueueCalls.Load() != 1 || saver.putCalls.Load() != 0 || len(broker.ready) != 0 {
							t.Fatal("valid queue bypassed atomic enqueue")
						}
					} else if saver.putCalls.Load() != 1 || len(broker.ready) != 1 {
						t.Fatal("valid queue bypassed independent enqueue")
					}
				})
			}
		})
	}
}
