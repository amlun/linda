package redis

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/gomodule/redigo/redis"
	"github.com/sirupsen/logrus"
)

const (
	// QueueName is the main queue name.
	QueueName = "queue:%s"
	// ReservedQueueName contains jobs awaiting acknowledgement.
	ReservedQueueName = "queue:%s:reserved"
	// DelayedQueueName contains jobs scheduled for a later time.
	DelayedQueueName = "queue:%s:delayed"
)

// Broker is a broker driver backed by Redis. Queue names must not end in
// ":reserved" or ":delayed", which are reserved for internal sorted-set keys.
type Broker struct {
	mu   sync.RWMutex
	url  string
	pool *redis.Pool
}

// Connect validates the configuration and connects to the Redis backend.
// A failed reconnect leaves the existing connection pool usable.
func (r *Broker) Connect(rawURL string, timeout time.Duration) error {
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

// Close closes the broker. Closing a nil or unconnected broker is safe.
func (r *Broker) Close() error {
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

func (r *Broker) connection() (redis.Conn, error) {
	return r.connectionContext(context.Background())
}

func (r *Broker) connectionContext(ctx context.Context) (redis.Conn, error) {
	if r == nil {
		return nil, errRedisNotConnected
	}
	r.mu.RLock()
	pool := r.pool
	r.mu.RUnlock()
	return getRedisConnectionContext(ctx, pool)
}

// MigrateExpiredJobs appends at most 100 expired delayed jobs and 100 expired
// reserved jobs to the ready queue per call. Each source keeps Redis score order
// (with member order breaking ties), and existing ready jobs remain first.
func (r *Broker) MigrateExpiredJobs(queue string) {
	if err := validateRedisQueue(queue); err != nil {
		logrus.Error(err)
		return
	}
	conn, err := r.connection()
	if err != nil {
		logrus.Error(err)
		return
	}
	defer conn.Close()
	ready := fmt.Sprintf(QueueName, queue)
	now := time.Now().Unix()
	for _, source := range []string{DelayedQueueName, ReservedQueueName} {
		if _, err := migrateJobsScript.Do(conn, fmt.Sprintf(source, queue), ready, now); err != nil {
			logrus.Errorf("migrate expired jobs for queue %q: %v", queue, err)
		}
	}
}

// Reserve removes the next ready job and optionally reserves it for timeout
// seconds. A zero timeout removes it directly. An empty queue returns "", nil.
func (r *Broker) Reserve(queue string, timeout int64) (string, error) {
	if err := validateRedisQueue(queue); err != nil {
		return "", err
	}
	expires, err := delayAt(timeout)
	if err != nil {
		return "", err
	}
	conn, err := r.connection()
	if err != nil {
		return "", err
	}
	defer conn.Close()
	var reply interface{}
	if timeout > 0 {
		reply, err = reserveJobScript.Do(conn, fmt.Sprintf(QueueName, queue), fmt.Sprintf(ReservedQueueName, queue), expires)
	} else {
		reply, err = conn.Do("LPOP", fmt.Sprintf(QueueName, queue))
	}
	id, err := redis.String(reply, err)
	if errors.Is(err, redis.ErrNil) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", errors.New("redis ready queue contains an empty job ID")
	}
	return id, nil
}

// Delete acknowledges a reserved job. Deleting an absent job is safe.
func (r *Broker) Delete(queue, id string) error {
	if err := validateRedisJobID(queue, id); err != nil {
		return err
	}
	conn, err := r.connection()
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = conn.Do("ZREM", fmt.Sprintf(ReservedQueueName, queue), id)
	return err
}

// Release moves a reserved job to the delayed queue for delay seconds.
func (r *Broker) Release(queue, id string, delay int64) error {
	if err := validateRedisJobID(queue, id); err != nil {
		return err
	}
	expires, err := delayAt(delay)
	if err != nil {
		return err
	}
	conn, err := r.connection()
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = releaseJobScript.Do(conn, fmt.Sprintf(DelayedQueueName, queue), fmt.Sprintf(ReservedQueueName, queue), id, expires)
	return err
}

// Push appends a job to the ready queue.
func (r *Broker) Push(queue, id string) error {
	return r.PushContext(context.Background(), queue, id)
}

// PushContext appends a job to the ready queue and supports cancellation.
func (r *Broker) PushContext(ctx context.Context, queue, id string) error {
	if err := validateRedisJobID(queue, id); err != nil {
		return err
	}
	conn, err := r.connectionContext(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = doRedisContext(conn, ctx, "RPUSH", fmt.Sprintf(QueueName, queue), id)
	return err
}

// Later schedules a job to become ready after delay seconds.
func (r *Broker) Later(queue, id string, delay int64) error {
	return r.LaterContext(context.Background(), queue, id, delay)
}

// LaterContext schedules a job after delay seconds and supports cancellation.
func (r *Broker) LaterContext(ctx context.Context, queue, id string, delay int64) error {
	if err := validateRedisJobID(queue, id); err != nil {
		return err
	}
	expires, err := delayAt(delay)
	if err != nil {
		return err
	}
	conn, err := r.connectionContext(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	_, err = doRedisContext(conn, ctx, "ZADD", fmt.Sprintf(DelayedQueueName, queue), expires, id)
	return err
}

// ValidateQueue checks naming rules without connecting to Redis. A ready queue
// ending in an internal suffix would alias another queue's reserved or delayed
// sorted set. Linda calls this before Init or Enqueue can take effect.
func (*Broker) ValidateQueue(queue string) error {
	return validateRedisQueue(queue)
}

func validateRedisQueue(queue string) error {
	if queue == "" {
		return errors.New("redis queue must not be empty")
	}
	if strings.HasSuffix(queue, ":reserved") || strings.HasSuffix(queue, ":delayed") {
		return fmt.Errorf("redis queue %q must not end with :reserved or :delayed", queue)
	}
	return nil
}

func validateRedisJobID(queue, id string) error {
	if err := validateRedisQueue(queue); err != nil {
		return err
	}
	if id == "" {
		return errors.New("redis job ID must not be empty")
	}
	return nil
}

func delayAt(delay int64) (int64, error) {
	now := time.Now().Unix()
	if delay < 0 || delay > math.MaxInt64-now {
		return 0, errors.New("redis delay must be nonnegative and fit a UNIX timestamp")
	}
	return now + delay, nil
}
