package redis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/amlun/linda/backend"
	"github.com/gomodule/redigo/redis"
)

const (
	// JobInfoPrefix is the Redis key format for persisted jobs.
	JobInfoPrefix = "linda:job:%s:info"
)

// Saver persists job records in Redis.
type Saver struct {
	mu   sync.RWMutex
	url  string
	pool *redis.Pool
}

// Connect validates the configuration and connects to the Redis backend.
// A failed reconnect leaves the existing connection pool usable.
func (r *Saver) Connect(rawURL string, timeout time.Duration) error {
	if r == nil {
		return errRedisNotConnected
	}
	pool, err := newRedisPool(rawURL, timeout)
	if err != nil {
		return err
	}
	r.mu.Lock()
	previous := r.pool
	r.url, r.pool = rawURL, pool
	r.mu.Unlock()
	if previous != nil {
		return previous.Close()
	}
	return nil
}

// Close closes the saver. Closing a nil or unconnected saver is safe.
func (r *Saver) Close() error {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	pool := r.pool
	r.pool = nil
	r.mu.Unlock()
	if pool == nil {
		return nil
	}
	return pool.Close()
}

func (r *Saver) connectionContext(ctx context.Context) (redis.Conn, error) {
	if r == nil {
		return nil, errRedisNotConnected
	}
	r.mu.RLock()
	pool := r.pool
	r.mu.RUnlock()
	return getRedisConnectionContext(ctx, pool)
}

// Put persists a complete job record.
func (r *Saver) Put(job *backend.Job) error {
	return r.PutContext(context.Background(), job)
}

// PutContext persists a complete job record and supports cancellation.
func (r *Saver) PutContext(ctx context.Context, job *backend.Job) error {
	if err := validateRedisJob(job); err != nil {
		return err
	}
	data, err := json.Marshal(job)
	if err != nil {
		return fmt.Errorf("encode redis job %q: %w", job.ID, err)
	}
	conn, err := r.connectionContext(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = doRedisContext(conn, ctx, "SET", fmt.Sprintf(JobInfoPrefix, job.ID), data)
	return err
}

// Get retrieves a job. Missing records return redis.ErrNil; malformed records
// return an error and never a nil job with a nil error.
func (r *Saver) Get(id string) (*backend.Job, error) {
	job, err := r.GetContext(context.Background(), id)
	if errors.Is(err, redis.ErrNil) {
		return nil, redis.ErrNil // Preserve direct comparisons in legacy callers.
	}
	return job, err
}

// GetContext retrieves a job. Missing records match both backend.ErrJobNotFound
// and redis.ErrNil through errors.Is.
func (r *Saver) GetContext(ctx context.Context, id string) (*backend.Job, error) {
	if id == "" {
		return nil, errors.New("redis job ID must not be empty")
	}
	conn, err := r.connectionContext(ctx)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	data, err := redis.Bytes(doRedisContext(conn, ctx, "GET", fmt.Sprintf(JobInfoPrefix, id)))
	if errors.Is(err, redis.ErrNil) {
		return nil, errors.Join(backend.ErrJobNotFound, redis.ErrNil)
	}
	if err != nil {
		return nil, err
	}
	var job *backend.Job
	if err := json.Unmarshal(data, &job); err != nil {
		return nil, fmt.Errorf("decode redis job %q: %w", id, err)
	}
	if err := validateRedisJob(job); err != nil {
		return nil, fmt.Errorf("invalid stored redis job %q: %w", id, err)
	}
	if job.ID != id {
		return nil, fmt.Errorf("stored redis job ID %q does not match key ID %q", job.ID, id)
	}
	return job, nil
}

// Delete removes a job. Deleting an absent job is safe.
func (r *Saver) Delete(id string) error {
	return r.DeleteContext(context.Background(), id)
}

// DeleteContext removes a job and supports cancellation.
func (r *Saver) DeleteContext(ctx context.Context, id string) error {
	if id == "" {
		return errors.New("redis job ID must not be empty")
	}
	conn, err := r.connectionContext(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = doRedisContext(conn, ctx, "DEL", fmt.Sprintf(JobInfoPrefix, id))
	return err
}

func validateRedisJob(job *backend.Job) error {
	if job == nil {
		return errors.New("redis job must not be nil")
	}
	// Saver keys depend only on the job ID. Broker-specific queue suffix rules
	// must not restrict jobs consumed by another backend, such as PostgreSQL.
	if job.Queue == "" {
		return errors.New("redis queue must not be empty")
	}
	if job.ID == "" {
		return errors.New("redis job ID must not be empty")
	}
	// JSON replaces invalid UTF-8, which would change routing fields while
	// leaving the Redis key or broker queue under the original bytes.
	if !utf8.ValidString(job.ID) || !utf8.ValidString(job.Queue) {
		return errors.New("redis job ID and queue must be valid UTF-8")
	}
	if job.Period < 0 || job.Retry < 0 {
		return errors.New("redis job period and retry must be nonnegative")
	}
	return nil
}
