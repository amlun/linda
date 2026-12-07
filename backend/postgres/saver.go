package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/amlun/linda/backend"
	"github.com/jackc/pgx/v5"
)

// Saver stores complete JSON job records. JSON rather than JSONB preserves
// arbitrary JSON payload strings, including escaped NUL characters. Routing
// fields must still be PostgreSQL-compatible text. Its zero value is disconnected.
type Saver struct {
	handle handle
}

var (
	_ backend.Saver        = (*Saver)(nil)
	_ backend.ContextSaver = (*Saver)(nil)
)

func (s *Saver) connection() *resource {
	if s == nil {
		return nil
	}
	return s.handle.snapshot()
}

// Connect opens an independent pool. Failed reconnects preserve the old pool.
func (s *Saver) Connect(rawURL string, timeout time.Duration) error {
	if s == nil {
		return backend.ErrNotConnected
	}
	return s.handle.connect(rawURL, timeout)
}

// Close detaches this saver and closes a pool only if Connect opened it.
// Borrowed Store views leave their shared pool and siblings usable.
func (s *Saver) Close() error {
	if s != nil {
		s.handle.close()
	}
	return nil
}

// Migrate explicitly creates tables for a standalone saver in an existing schema.
func (s *Saver) Migrate(ctx context.Context) error {
	return (&Store{resource: s.connection()}).Migrate(ctx)
}

func (s *Saver) Put(job *backend.Job) error {
	return s.PutContext(context.Background(), job)
}

func (s *Saver) Get(id string) (*backend.Job, error) {
	return s.GetContext(context.Background(), id)
}

func (s *Saver) Delete(id string) error {
	return s.DeleteContext(context.Background(), id)
}

// PutContext creates or replaces a saved job, independently of queue state. Use
// Store.Enqueue when saving and publishing must be atomic and duplicate-safe.
func (s *Saver) PutContext(ctx context.Context, job *backend.Job) error {
	data, err := encodeJob(job)
	if err != nil {
		return err
	}
	r := s.connection()
	ctx, cancel, err := r.operation(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	_, err = r.pool.Exec(ctx, `INSERT INTO `+r.jobs+` (id, queue, data) VALUES ($1, $2, $3::json)
		ON CONFLICT (id) DO UPDATE SET queue = EXCLUDED.queue, data = EXCLUDED.data`, job.ID, job.Queue, string(data))
	return err
}

// GetContext returns ErrJobNotFound for missing records and rejects malformed,
// null, or mismatched data instead of returning a nil job without an error.
func (s *Saver) GetContext(ctx context.Context, id string) (*backend.Job, error) {
	if err := validateText(id, "job ID"); err != nil {
		return nil, err
	}
	r := s.connection()
	ctx, cancel, err := r.operation(ctx)
	if err != nil {
		return nil, err
	}
	defer cancel()
	var storedQueue string
	var data []byte
	err = r.pool.QueryRow(ctx, `SELECT queue, data FROM `+r.jobs+` WHERE id = $1`, id).Scan(&storedQueue, &data)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, backend.ErrJobNotFound
	}
	if err != nil {
		return nil, err
	}
	var job *backend.Job
	if err := json.Unmarshal(data, &job); err != nil {
		return nil, fmt.Errorf("decode postgres job %q: %w", id, err)
	}
	if err := validateJob(job); err != nil {
		return nil, fmt.Errorf("invalid stored postgres job %q: %w", id, err)
	}
	if job.ID != id || job.Queue != storedQueue {
		return nil, fmt.Errorf("stored postgres job routing does not match key %q and queue %q", id, storedQueue)
	}
	return job, nil
}

// DeleteContext removes saved data without changing the queue. Missing records
// are ignored; independent lifecycle is intentional for mixed broker/saver use.
func (s *Saver) DeleteContext(ctx context.Context, id string) error {
	if err := validateText(id, "job ID"); err != nil {
		return err
	}
	r := s.connection()
	ctx, cancel, err := r.operation(ctx)
	if err != nil {
		return err
	}
	defer cancel()
	_, err = r.pool.Exec(ctx, `DELETE FROM `+r.jobs+` WHERE id = $1`, id)
	return err
}
