package linda

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

type statsBroker struct {
	*runtimeFakeBroker
	depth QueueDepth
	err   error
}

func (b *statsBroker) QueueStats(context.Context, string) (QueueDepth, error) {
	return b.depth, b.err
}

type cancelBroker struct {
	*runtimeFakeBroker
	removed bool
	err     error
}

func (b *cancelBroker) Cancel(context.Context, string, string) (bool, error) {
	return b.removed, b.err
}

func TestQueueStatsAndCancelHelpers(t *testing.T) {
	ctx := context.Background()
	if _, err := QueueStats(nil, newRuntimeBroker(nil), "jobs"); err == nil {
		t.Fatal("nil context was accepted")
	}
	if _, err := QueueStats(ctx, nil, "jobs"); err == nil {
		t.Fatal("nil broker was accepted")
	}
	if _, err := QueueStats(ctx, newRuntimeBroker(nil), "jobs"); err == nil {
		t.Fatal("broker without statistics was accepted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := QueueStats(cancelled, &statsBroker{runtimeFakeBroker: newRuntimeBroker(nil)}, "jobs"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled stats = %v", err)
	}
	depth, err := QueueStats(ctx, &statsBroker{runtimeFakeBroker: newRuntimeBroker(nil), depth: QueueDepth{Ready: 2, Delayed: 1}}, "jobs")
	if err != nil || depth != (QueueDepth{Ready: 2, Delayed: 1}) {
		t.Fatalf("stats = %+v, %v", depth, err)
	}

	if _, err := Cancel(ctx, newRuntimeBroker(nil), "jobs", "id"); err == nil {
		t.Fatal("broker without cancellation was accepted")
	}
	if _, err := Cancel(nil, &cancelBroker{runtimeFakeBroker: newRuntimeBroker(nil)}, "jobs", "id"); err == nil {
		t.Fatal("nil cancel context was accepted")
	}
	removed, err := Cancel(ctx, &cancelBroker{runtimeFakeBroker: newRuntimeBroker(nil), removed: true}, "jobs", "id")
	if err != nil || !removed {
		t.Fatalf("Cancel = %v, %v", removed, err)
	}
	if _, err := RenewLease(ctx, newRuntimeBroker(nil), Reservation{ID: "id", Queue: "jobs", Token: "token"}, 30); err == nil {
		t.Fatal("broker without renewal was accepted")
	}
	var nilBroker *runtimeFakeBroker
	if _, err := RenewLease(ctx, nilBroker, Reservation{}, 30); err == nil {
		t.Fatal("typed nil broker was accepted")
	}
}

func TestRuntimeConfigRetryAndRenewal(t *testing.T) {
	Close()
	t.Cleanup(Close)
	base := runtimeTestConfig()
	base.RetryDelay = 1500 * time.Millisecond
	if _, err := base.normalized(); err == nil || !strings.Contains(err.Error(), "retry delay") {
		t.Fatalf("fractional retry delay error = %v", err)
	}
	base = runtimeTestConfig()
	base.LeaseRenew = time.Duration(base.Timeout) * time.Second
	if _, err := base.normalized(); err == nil || !strings.Contains(err.Error(), "lease renewal") {
		t.Fatalf("long renewal error = %v", err)
	}
	base = runtimeTestConfig()
	base.LeaseRenew = time.Second
	if err := Init(base, newRuntimeBroker(nil), newRuntimeSaver(nil)); err == nil || !strings.Contains(err.Error(), "lease renewal") {
		t.Fatalf("unsupported renewal error = %v", err)
	}
	if err := Run(); err != ErrNotInitialized {
		t.Fatalf("rejected renewal published a runtime: %v", err)
	}
}
