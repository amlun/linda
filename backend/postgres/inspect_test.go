package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/amlun/linda/backend"
	"github.com/jackc/pgx/v5"
)

func TestPostgresQueueStatsCancelAndRenew(t *testing.T) {
	db := newTestDatabase(t, true, "_inspect")
	broker := db.store.Broker()
	t.Cleanup(func() { broker.Close() })
	ctx := context.Background()
	const queue = "inspect"
	depth, err := broker.QueueStats(ctx, queue)
	if err != nil || depth != (backend.QueueDepth{}) {
		t.Fatalf("empty stats = %+v, %v", depth, err)
	}
	for _, id := range []string{"ready-1", "ready-2"} {
		if err := broker.Push(queue, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := broker.Later(queue, "future", 3600); err != nil {
		t.Fatal(err)
	}
	lease := requireLease(t, broker, queue, 30)
	if lease.ID != "ready-1" {
		t.Fatalf("claimed %s", lease.ID)
	}
	depth, err = broker.QueueStats(ctx, queue)
	if err != nil || depth != (backend.QueueDepth{Ready: 1, Reserved: 1, Delayed: 1}) {
		t.Fatalf("stats = %+v, %v", depth, err)
	}
	removed, err := broker.Cancel(ctx, queue, lease.ID)
	if err != nil || removed {
		t.Fatalf("Cancel(live) = %v, %v", removed, err)
	}
	if err := broker.AckLease(ctx, lease); err != nil {
		t.Fatal(err)
	}
	removed, err = broker.Cancel(ctx, queue, "future")
	if err != nil || !removed {
		t.Fatalf("Cancel(delayed) = %v, %v", removed, err)
	}
	removed, err = broker.Cancel(ctx, queue, "ready-2")
	if err != nil || !removed {
		t.Fatalf("Cancel(ready) = %v, %v", removed, err)
	}
	depth, err = broker.QueueStats(ctx, queue)
	if err != nil || depth != (backend.QueueDepth{}) {
		t.Fatalf("stats after cancel = %+v, %v", depth, err)
	}
	requireNoJob(t, broker, queue)

	if err := broker.Push(queue, "renew"); err != nil {
		t.Fatal(err)
	}
	lease = requireLease(t, broker, queue, 30)
	renewed, err := broker.RenewLease(ctx, lease, 600)
	if err != nil {
		t.Fatal(err)
	}
	if renewed.ID != lease.ID || renewed.Queue != lease.Queue || renewed.Token != lease.Token {
		t.Fatalf("renewed reservation = %+v", renewed)
	}
	if !renewed.ExpiresAt.After(time.Now().Add(8 * time.Minute)) {
		t.Fatalf("renewed expiry = %v", renewed.ExpiresAt)
	}
	if err := broker.AckLease(ctx, renewed); err != nil {
		t.Fatal(err)
	}
	if _, err := broker.RenewLease(ctx, renewed, 30); !errors.Is(err, backend.ErrLeaseLost) {
		t.Fatalf("renew after ack = %v", err)
	}
}

func TestPostgresCancelAndRenewRejectStaleLeases(t *testing.T) {
	db := newTestDatabase(t, true, "_stale")
	broker := db.store.Broker()
	t.Cleanup(func() { broker.Close() })
	ctx := context.Background()
	const queue = "stale"
	if err := broker.Push(queue, "expired"); err != nil {
		t.Fatal(err)
	}
	expired := requireLease(t, broker, queue, 60)
	db.exec(t, `UPDATE `+pgx.Identifier{db.schema, "linda_queue"}.Sanitize()+` SET available_at = clock_timestamp() - interval '1 second' WHERE id = $1`, expired.ID)
	depth, err := broker.QueueStats(ctx, queue)
	if err != nil || depth != (backend.QueueDepth{Ready: 1}) {
		t.Fatalf("expired lease stats = %+v, %v", depth, err)
	}
	removed, err := broker.Cancel(ctx, queue, expired.ID)
	if err != nil || !removed {
		t.Fatalf("Cancel(expired) = %v, %v", removed, err)
	}
	if _, err := broker.RenewLease(ctx, expired, 60); !errors.Is(err, backend.ErrLeaseLost) {
		t.Fatalf("renew expired = %v", err)
	}

	if err := broker.Push(queue, "replaced"); err != nil {
		t.Fatal(err)
	}
	replaced := requireLease(t, broker, queue, 60)
	db.exec(t, `UPDATE `+pgx.Identifier{db.schema, "linda_queue"}.Sanitize()+` SET lease_token = 'other' WHERE id = $1`, replaced.ID)
	if _, err := broker.RenewLease(ctx, replaced, 60); !errors.Is(err, backend.ErrLeaseLost) {
		t.Fatalf("renew replaced = %v", err)
	}
	removed, err = broker.Cancel(ctx, queue, replaced.ID)
	if err != nil || removed {
		t.Fatalf("Cancel(replaced live lease) = %v, %v", removed, err)
	}
}

func TestPostgresInspectValidation(t *testing.T) {
	db := newTestDatabase(t, true, "_invalid")
	broker := db.store.Broker()
	t.Cleanup(func() { broker.Close() })
	ctx := context.Background()
	if _, err := broker.QueueStats(ctx, ""); err == nil {
		t.Fatal("empty queue was accepted")
	}
	if _, err := broker.Cancel(ctx, "queue", ""); err == nil {
		t.Fatal("empty ID was accepted")
	}
	if _, err := broker.RenewLease(ctx, backend.Reservation{}, 30); err == nil {
		t.Fatal("empty reservation was accepted")
	}
	if _, err := broker.RenewLease(ctx, backend.Reservation{ID: "id", Queue: "queue", Token: "token"}, 0); err == nil {
		t.Fatal("zero renewal timeout was accepted")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := broker.QueueStats(cancelled, "queue"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled stats = %v", err)
	}
	var disconnected *Broker
	if _, err := disconnected.QueueStats(ctx, "queue"); !errors.Is(err, backend.ErrNotConnected) {
		t.Fatalf("disconnected stats = %v", err)
	}
	if _, err := disconnected.Cancel(ctx, "queue", "id"); !errors.Is(err, backend.ErrNotConnected) {
		t.Fatalf("disconnected cancel = %v", err)
	}
	if _, err := disconnected.RenewLease(ctx, backend.Reservation{ID: "id", Queue: "queue", Token: "token"}, 30); !errors.Is(err, backend.ErrNotConnected) {
		t.Fatalf("disconnected renew = %v", err)
	}
}
