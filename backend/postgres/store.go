package postgres

import (
	"context"
	"errors"
	"fmt"

	"github.com/amlun/linda/backend"
	"github.com/jackc/pgx/v5"
)

// Store owns a shared PostgreSQL pool and coordinates transactional operations.
// Internal transactions use READ COMMITTED so connection defaults cannot turn
// lease checks after a lock wait into serialization failures.
// Broker and Saver return independently closable views of that pool. The caller
// must Close the Store, even after closing all its views.
type Store struct {
	resource *resource
}

var _ backend.AtomicBackend = (*Store)(nil)

// Open validates a PostgreSQL URL and verifies connectivity. It does not create
// schemas or tables; call Migrate explicitly before using a new installation.
func Open(ctx context.Context, rawURL string) (*Store, error) {
	r, err := openResource(ctx, rawURL, 0)
	if err != nil {
		return nil, err
	}
	return &Store{resource: r}, nil
}

func (s *Store) connection() *resource {
	if s == nil {
		return nil
	}
	return s.resource
}

// Broker returns a borrowed view. Closing it does not affect the Store or Saver.
func (s *Store) Broker() *Broker {
	return &Broker{handle: handle{resource: s.connection()}}
}

// Saver returns a borrowed view. Closing it does not affect the Store or Broker.
func (s *Store) Saver() *Saver {
	return &Saver{handle: handle{resource: s.connection()}}
}

// Close cancels active operations and closes the owned pool. It is safe to call
// repeatedly and on a nil Store. Previously returned views become disconnected.
func (s *Store) Close() error {
	s.connection().close()
	return nil
}

// Migrate creates Linda's tables and index inside the configured existing schema.
// A transaction-level advisory lock serializes concurrent migrations, including
// their PostgreSQL catalog changes. No schema is created automatically.
func (s *Store) Migrate(ctx context.Context) error {
	r := s.connection()
	ctx, cancel, err := r.operation(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	// Include database and schema, so installations in different namespaces do
	// not unnecessarily serialize. A hash collision merely serializes work.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(current_database() || ':' || $1 || ':linda:postgres:v1', 0))`, r.schema); err != nil {
		return err
	}
	statements := []string{
		`CREATE TABLE IF NOT EXISTS ` + r.jobs + ` (
			id text PRIMARY KEY CHECK (id <> ''),
			queue text NOT NULL CHECK (queue <> ''),
			data json NOT NULL
		)`,
		`CREATE TABLE IF NOT EXISTS ` + r.queue + ` (
			queue text NOT NULL CHECK (queue <> ''),
			id text NOT NULL CHECK (id <> ''),
			available_at timestamptz NOT NULL DEFAULT clock_timestamp(),
			lease_token text,
			sequence bigint GENERATED ALWAYS AS IDENTITY,
			PRIMARY KEY (queue, id)
		)`,
		// PostgreSQL places indexes in their table's schema and does not accept
		// a schema-qualified index name in CREATE INDEX.
		`CREATE INDEX IF NOT EXISTS ` + pgx.Identifier{"linda_queue_available_idx"}.Sanitize() +
			` ON ` + r.queue + ` (queue, available_at, sequence)`,
	}
	for _, statement := range statements {
		if _, err := tx.Exec(ctx, statement); err != nil {
			return fmt.Errorf("migrate postgres schema %q: %w", r.schema, err)
		}
	}
	return tx.Commit(ctx)
}

// Enqueue atomically inserts a new saved job and its queue entry. Existing data
// or pending IDs are never overwritten. Duplicate insertions roll back both parts.
func (s *Store) Enqueue(ctx context.Context, job *backend.Job, delay int64) error {
	data, err := encodeJob(job)
	if err != nil {
		return err
	}
	if err := validateDelay(delay); err != nil {
		return err
	}
	r := s.connection()
	ctx, cancel, err := r.operation(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `INSERT INTO `+r.jobs+` (id, queue, data) VALUES ($1, $2, $3::json)`, job.ID, job.Queue, string(data)); err != nil {
		return duplicateError(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO `+r.queue+` (queue, id, available_at) VALUES ($1, $2, clock_timestamp() + $3::bigint * interval '1 second')`, job.Queue, job.ID, delay); err != nil {
		return duplicateError(err)
	}
	return tx.Commit(ctx)
}

// Finish saves execution state and acknowledges or reschedules a live lease in
// one transaction. It rejects mismatched, expired or superseded leases and rolls
// back the data update when any part of the transition fails.
func (s *Store) Finish(ctx context.Context, reservation backend.Reservation, job *backend.Job, completion backend.Completion) error {
	if err := validateReservation(reservation); err != nil {
		return err
	}
	data, err := encodeJob(job)
	if err != nil {
		return err
	}
	if reservation.ID != job.ID || reservation.Queue != job.Queue {
		return errors.New("postgres completion job does not match its reservation")
	}
	if err := validateCompletion(completion); err != nil {
		return err
	}
	r := s.connection()
	ctx, cancel, err := r.operation(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := lockReservation(ctx, tx, r, reservation); err != nil {
		return err
	}
	if err := checkReservation(ctx, tx, r, reservation); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE `+r.jobs+` SET queue = $2, data = $3::json WHERE id = $1`, job.ID, job.Queue, string(data))
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return backend.ErrJobNotFound
	}
	// Saving may have waited on a row lock. Recheck against the current database
	// clock after that wait; an expired lease must not commit any state changes.
	if err := transitionReservation(ctx, tx, r, reservation, completion); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func lockReservation(ctx context.Context, tx pgx.Tx, r *resource, reservation backend.Reservation) error {
	var found int
	err := tx.QueryRow(ctx, `SELECT 1 FROM `+r.queue+` WHERE queue = $1 AND id = $2 FOR UPDATE`, reservation.Queue, reservation.ID).Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return backend.ErrLeaseLost
	}
	return err
}

func checkReservation(ctx context.Context, tx pgx.Tx, r *resource, reservation backend.Reservation) error {
	var valid bool
	if err := tx.QueryRow(ctx, `SELECT COALESCE(lease_token = $3 AND available_at > clock_timestamp(), false) FROM `+r.queue+` WHERE queue = $1 AND id = $2`, reservation.Queue, reservation.ID, reservation.Token).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return backend.ErrLeaseLost
	}
	return nil
}

func transitionReservation(ctx context.Context, tx pgx.Tx, r *resource, reservation backend.Reservation, completion backend.Completion) error {
	var affected int64
	if completion.Reschedule {
		tag, err := tx.Exec(ctx, `UPDATE `+r.queue+` SET lease_token = NULL, available_at = clock_timestamp() + $4::bigint * interval '1 second' WHERE queue = $1 AND id = $2 AND lease_token = $3 AND available_at > clock_timestamp()`, reservation.Queue, reservation.ID, reservation.Token, completion.Delay)
		if err != nil {
			return err
		}
		affected = tag.RowsAffected()
	} else {
		tag, err := tx.Exec(ctx, `DELETE FROM `+r.queue+` WHERE queue = $1 AND id = $2 AND lease_token = $3 AND available_at > clock_timestamp()`, reservation.Queue, reservation.ID, reservation.Token)
		if err != nil {
			return err
		}
		affected = tag.RowsAffected()
	}
	if affected == 0 {
		return backend.ErrLeaseLost
	}
	return nil
}
