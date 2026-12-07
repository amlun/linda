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

// QueueDepth is a logical snapshot of one queue. Ready counts entries that can
// be claimed now, including delayed entries that are already due and reservations
// whose lease has expired. Reserved counts live reservations. Delayed counts
// entries scheduled for the future. Drivers may use their own clock: Redis uses
// the client clock that migration already uses, and PostgreSQL uses the database
// clock. Counts are entries, not necessarily distinct IDs.
type QueueDepth struct {
	Ready    int64
	Reserved int64
	Delayed  int64
}

// QueueInspector is an optional Broker capability for operational snapshots.
// It must not reserve, migrate, or otherwise change queue membership.
type QueueInspector interface {
	QueueStats(ctx context.Context, queue string) (QueueDepth, error)
}

// JobCanceler is an optional Broker capability. Cancel removes one ID from the
// ready and delayed queues and reports whether it removed anything. A live
// reservation is left in place so the worker holding it can still finish.
// Cancel does not delete the saved job record.
type JobCanceler interface {
	Cancel(ctx context.Context, queue, id string) (bool, error)
}

// LeaseRenewer is an optional Broker capability for token-based reservations.
// RenewLease extends a live lease by timeout seconds, keeps the same token, and
// rejects an expired or superseded reservation with ErrLeaseLost. Linda uses it
// only when Config.LeaseRenew is positive.
type LeaseRenewer interface {
	RenewLease(ctx context.Context, reservation Reservation, timeout int64) (Reservation, error)
}

// ReserveReadyBroker is an optional Broker capability for drivers that migrate
// expired IDs separately from Reserve. ReserveReady performs that migration and
// then reserves one ready ID, preserving the order and batch limits of
// MigrateExpiredJobs followed by Reserve. Linda's poller uses it instead of
// those two calls when the broker does not implement LeaseBroker. A failure
// must not drop an ID that the separate calls would have kept.
type ReserveReadyBroker interface {
	ReserveReady(queue string, timeout int64) (string, error)
}
