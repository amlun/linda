// Package backend defines the storage contracts shared by Linda and its drivers.
// Driver packages depend on this package rather than the Linda runtime, allowing
// applications to use storage independently and register additional backends.
package backend

import (
	"context"
	"errors"
	"time"
)

var (
	ErrJobNotFound  = errors.New("linda: job not found")
	ErrLeaseLost    = errors.New("linda: reservation lease lost")
	ErrJobExists    = errors.New("linda: job already exists")
	ErrNotConnected = errors.New("linda: backend not connected")
)

// Broker transports job IDs. All methods must support concurrent calls.
// Times in the legacy API are expressed in seconds.
type Broker interface {
	Connect(rawURL string, timeout time.Duration) error
	Close() error
	MigrateExpiredJobs(queue string)
	Reserve(queue string, timeout int64) (string, error)
	Delete(queue, id string) error
	Release(queue, id string, delay int64) error
	Push(queue, id string) error
	Later(queue, id string, delay int64) error
}

// QueueValidator is an optional Broker capability for backend-specific queue
// naming rules. Validation must not perform I/O or change backend state. Linda
// calls it during Init and Enqueue before taking ownership or writing job data.
type QueueValidator interface {
	ValidateQueue(queue string) error
}

// Saver persists job definitions and execution state. Implementations must
// support concurrent calls. Completed records remain until explicitly deleted.
type Saver interface {
	Connect(rawURL string, timeout time.Duration) error
	Close() error
	Put(job *Job) error
	Get(id string) (*Job, error)
	Delete(id string) error
}

// Reservation identifies one delivery attempt. A new claim must receive a new
// token, even when the ID is unchanged. An empty ID denotes an empty queue.
type Reservation struct {
	ID        string
	Queue     string
	Token     string
	ExpiresAt time.Time
}

// LeaseBroker is an optional Broker capability used automatically by Linda.
// ReserveLease requires a positive timeout in seconds. AckLease and ReleaseLease
// must reject an expired or superseded reservation with ErrLeaseLost.
type LeaseBroker interface {
	ReserveLease(ctx context.Context, queue string, timeout int64) (Reservation, error)
	AckLease(ctx context.Context, reservation Reservation) error
	ReleaseLease(ctx context.Context, reservation Reservation, delay int64) error
}

// ContextBroker optionally supports cancellable publishing operations.
type ContextBroker interface {
	PushContext(ctx context.Context, queue, id string) error
	LaterContext(ctx context.Context, queue, id string, delay int64) error
}

// ContextSaver optionally supports cancellable persistence operations.
type ContextSaver interface {
	PutContext(ctx context.Context, job *Job) error
	GetContext(ctx context.Context, id string) (*Job, error)
	DeleteContext(ctx context.Context, id string) error
}

// Completion selects acknowledgment or rescheduling after saving an attempt.
// Delay is in seconds, must be nonnegative, and must be zero unless Reschedule
// is true. A zero-delay reschedule becomes immediately eligible.
type Completion struct {
	Reschedule bool
	Delay      int64
}

// AtomicBackend persists data and queue transitions in a single transaction.
// Enqueue must reject duplicate jobs without changing existing records. Finish
// must validate the reservation before saving state or changing the queue.
type AtomicBackend interface {
	Enqueue(ctx context.Context, job *Job, delay int64) error
	Finish(ctx context.Context, reservation Reservation, job *Job, completion Completion) error
}

// AtomicBroker optionally identifies a transactional coordinator shared with a
// saver. AtomicWith returns nil unless the pair can use the same transaction;
// merely connecting two drivers to the same URL does not establish that.
type AtomicBroker interface {
	AtomicWith(saver Saver) AtomicBackend
}
