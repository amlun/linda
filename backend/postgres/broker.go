package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/amlun/linda/backend"
	"github.com/jackc/pgx/v5"
)

// Broker implements PostgreSQL ready, delayed and reserved jobs. Its zero value
// is disconnected and can be initialized with Connect.
type Broker struct {
	handle handle
}

var (
	_ backend.Broker        = (*Broker)(nil)
	_ backend.LeaseBroker   = (*Broker)(nil)
	_ backend.ContextBroker = (*Broker)(nil)
	_ backend.AtomicBroker  = (*Broker)(nil)
)

func (b *Broker) connection() *resource {
	if b == nil {
		return nil
	}
	return b.handle.snapshot()
}

// Connect opens an independent pool. A failed reconnect preserves the old pool.
// The timeout bounds connection setup and each operation.
func (b *Broker) Connect(rawURL string, timeout time.Duration) error {
	if b == nil {
		return backend.ErrNotConnected
	}
	return b.handle.connect(rawURL, timeout)
}

// Close detaches this broker and closes its pool only if Connect opened it.
// Views returned by Store.Broker never close the Store's shared pool.
func (b *Broker) Close() error {
	if b != nil {
		b.handle.close()
	}
	return nil
}

// Migrate explicitly initializes tables for a standalone broker. It does not
// recover leases; expired reservations become claimable without migration.
func (b *Broker) Migrate(ctx context.Context) error {
	return (&Store{resource: b.connection()}).Migrate(ctx)
}

// MigrateExpiredJobs is a no-op: available_at already indexes delayed jobs and
// lease expirations. It exists for compatibility with the legacy Broker API.
func (b *Broker) MigrateExpiredJobs(string) {}

// AtomicWith returns a transaction coordinator only for currently connected
// views of the same Store resource. Equal URLs on independent pools do not match.
func (b *Broker) AtomicWith(saver backend.Saver) backend.AtomicBackend {
	s, ok := saver.(*Saver)
	if !ok || s == nil {
		return nil
	}
	r := b.connection()
	if r == nil || r.closed.Load() || r != s.connection() {
		return nil
	}
	return &Store{resource: r}
}

// Reserve consumes an eligible job directly when timeout is zero. Positive
// timeouts create a lease but return only its ID; use ReserveLease for safe ack.
func (b *Broker) Reserve(queue string, timeout int64) (string, error) {
	if timeout != 0 {
		reservation, err := b.ReserveLease(context.Background(), queue, timeout)
		return reservation.ID, err
	}
	if err := validateText(queue, "queue"); err != nil {
		return "", err
	}
	r := b.connection()
	ctx, cancel, err := r.operation(context.Background())
	if err != nil {
		return "", err
	}
	defer cancel()
	var id string
	err = r.pool.QueryRow(ctx, `WITH candidate AS (
		SELECT queue, id FROM `+r.queue+`
		WHERE queue = $1 AND available_at <= statement_timestamp()
		ORDER BY available_at, sequence
		FOR UPDATE SKIP LOCKED LIMIT 1
	) DELETE FROM `+r.queue+` AS q USING candidate AS c
	WHERE q.queue = c.queue AND q.id = c.id RETURNING q.id`, queue).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// ReserveLease claims one eligible job with a fresh token. Claimed jobs become
// eligible again at the returned database expiry time, without a cleanup scan.
func (b *Broker) ReserveLease(ctx context.Context, queue string, timeout int64) (backend.Reservation, error) {
	var reservation backend.Reservation
	if err := validateText(queue, "queue"); err != nil {
		return reservation, err
	}
	if err := validateDelay(timeout); err != nil {
		return reservation, err
	}
	if timeout == 0 {
		return reservation, errors.New("postgres lease timeout must be positive")
	}
	token, err := newToken()
	if err != nil {
		return reservation, err
	}
	r := b.connection()
	ctx, cancel, err := r.operation(ctx)
	if err != nil {
		return reservation, err
	}
	defer cancel()
	err = r.pool.QueryRow(ctx, `WITH candidate AS (
		SELECT queue, id FROM `+r.queue+`
		WHERE queue = $1 AND available_at <= statement_timestamp()
		ORDER BY available_at, sequence
		FOR UPDATE SKIP LOCKED LIMIT 1
	) UPDATE `+r.queue+` AS q
	SET lease_token = $2, available_at = clock_timestamp() + $3::bigint * interval '1 second'
	FROM candidate AS c WHERE q.queue = c.queue AND q.id = c.id
	RETURNING q.id, q.queue, q.lease_token, q.available_at`, queue, token, timeout).
		Scan(&reservation.ID, &reservation.Queue, &reservation.Token, &reservation.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return backend.Reservation{}, nil
	}
	return reservation, err
}

// AckLease acknowledges only a currently live reservation. ExpiresAt is
// informational; the server-side token and database clock are authoritative.
func (b *Broker) AckLease(ctx context.Context, reservation backend.Reservation) error {
	return b.completeLease(ctx, reservation, backend.Completion{})
}

// ReleaseLease schedules another delivery after delay seconds, rejecting expired
// or superseded reservations before changing anything.
func (b *Broker) ReleaseLease(ctx context.Context, reservation backend.Reservation, delay int64) error {
	return b.completeLease(ctx, reservation, backend.Completion{Reschedule: true, Delay: delay})
}

func (b *Broker) completeLease(ctx context.Context, reservation backend.Reservation, completion backend.Completion) error {
	if err := validateReservation(reservation); err != nil {
		return err
	}
	if err := validateCompletion(completion); err != nil {
		return err
	}
	r := b.connection()
	ctx, cancel, err := r.operation(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	// A lock wait must observe a replacement token, even if the connection's
	// default isolation level would otherwise cause a serialization failure.
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockReservation(ctx, tx, r, reservation); err != nil {
		return err
	}
	// Executed only after the row lock was acquired; clock_timestamp observes
	// expiry during a lock wait rather than the statement/transaction start.
	if err := transitionReservation(ctx, tx, r, reservation, completion); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Delete acknowledges a reserved ID without checking its token. An absent or
// unreserved job is ignored. Prefer AckLease when multiple consumers may recover
// expired tasks, since this legacy operation can affect a newer reservation.
func (b *Broker) Delete(queue, id string) error {
	if err := validateRouting(queue, id); err != nil {
		return err
	}
	r := b.connection()
	ctx, cancel, err := r.operation(context.Background())
	if err != nil {
		return err
	}
	defer cancel()
	_, err = r.pool.Exec(ctx, `DELETE FROM `+r.queue+` WHERE queue = $1 AND id = $2 AND lease_token IS NOT NULL`, queue, id)
	return err
}

// Release reschedules a reserved ID without checking its token. It returns
// ErrLeaseLost if the ID is absent or not reserved. Prefer ReleaseLease.
func (b *Broker) Release(queue, id string, delay int64) error {
	if err := validateRouting(queue, id); err != nil {
		return err
	}
	if err := validateDelay(delay); err != nil {
		return err
	}
	r := b.connection()
	ctx, cancel, err := r.operation(context.Background())
	if err != nil {
		return err
	}
	defer cancel()
	tag, err := r.pool.Exec(ctx, `UPDATE `+r.queue+` SET lease_token = NULL, available_at = clock_timestamp() + $3::bigint * interval '1 second' WHERE queue = $1 AND id = $2 AND lease_token IS NOT NULL`, queue, id, delay)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return backend.ErrLeaseLost
	}
	return nil
}

func (b *Broker) Push(queue, id string) error {
	return b.PushContext(context.Background(), queue, id)
}

func (b *Broker) Later(queue, id string, delay int64) error {
	return b.LaterContext(context.Background(), queue, id, delay)
}

// PushContext publishes an immediately eligible ID. Pending duplicates return
// ErrJobExists and leave their original availability and lease untouched.
func (b *Broker) PushContext(ctx context.Context, queue, id string) error {
	return b.LaterContext(ctx, queue, id, 0)
}

// LaterContext publishes a delayed ID without requiring a matching saved record,
// allowing the broker and saver to use different storage backends.
func (b *Broker) LaterContext(ctx context.Context, queue, id string, delay int64) error {
	if err := validateRouting(queue, id); err != nil {
		return err
	}
	if err := validateDelay(delay); err != nil {
		return err
	}
	r := b.connection()
	ctx, cancel, err := r.operation(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	_, err = r.pool.Exec(ctx, `INSERT INTO `+r.queue+` (queue, id, available_at) VALUES ($1, $2, clock_timestamp() + $3::bigint * interval '1 second')`, queue, id, delay)
	return duplicateError(err)
}
