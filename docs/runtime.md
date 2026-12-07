# Runtime and job lifecycle

[Documentation](README.md) · [Redis](redis.md) · [PostgreSQL](postgresql.md)

Linda runs one initialized runtime per process. A runtime polls one queue and
dispatches reservations to a configurable number of worker goroutines. Producers
can publish through the same interfaces without starting a runtime.

## Publishing jobs

Use `linda.Enqueue(ctx, broker, saver, job, delay)` to persist a job and publish its
ID. The delay is in seconds; zero makes the job immediately eligible. The helper
uses a shared transaction when the supplied drivers provide one. Otherwise it
saves first and publishes second.

Before writing, `Enqueue` validates the job, nonempty routing fields, valid UTF-8
without NUL, nonnegative `Retry`, and nonnegative delay/period values that fit a
`time.Duration`. It also applies the broker's optional `QueueValidator` before any
write. Redis brokers reject queue names ending in `:reserved` or `:delayed`; see
[Redis queue naming](redis.md#queue-and-persistence-model). Payload arguments must
be JSON-serializable for the built-in savers. Use a new ID for each logical job;
avoid republishing an ID while it is pending or running. With independent pairs,
the built-in savers upsert existing records; a later publish failure does not undo
a payload or state replacement.

The `ctx` argument applies to storage and publishing. It does not become the
handler's execution context. Cancellation interrupts context-aware operations;
a legacy driver call retains its own timeout, and cancellation prevents the next
step after that call returns.

### Job fields

| Field | Meaning |
| --- | --- |
| `ID` | Saved-record identity. Use an application-generated unique value. |
| `Queue` | Queue used for publishing and consumption. It must match the consumer configuration. |
| `Payload.Class` | Name registered with `RegisterWorkers`. |
| `Payload.Args` | Arguments passed to the handler after JSON decoding. |
| `CreatedAt` | Application-supplied creation time; it does not determine eligibility. |
| `Period` | Seconds between completing an attempt and scheduling the next periodic delivery. Zero selects one-shot behavior. |
| `Retry` | Maximum consecutive failed attempts for a one-shot job. |
| `State` | Persisted execution counters and the most recent successful execution time. |

Both built-in savers serialize the complete job as JSON. Arguments decoded into
`interface{}` use standard `encoding/json` types: numbers become `float64`, arrays
become `[]interface{}`, and objects become `map[string]interface{}`. Concrete Go
argument types are not preserved automatically.

## Running a consumer

This complete Redis consumer reads `LINDA_REDIS_URL` with a localhost default,
handles `print` jobs from the `examples` queue, and drains on `SIGINT` or `SIGTERM`:

```go
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/amlun/linda"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	rawURL := os.Getenv("LINDA_REDIS_URL")
	if rawURL == "" {
		rawURL = "redis://localhost:6379/0?timeout=1000"
	}
	b, err := linda.NewBroker(rawURL)
	if err != nil {
		return err
	}
	defer b.Close()
	s, err := linda.NewSaver(rawURL)
	if err != nil {
		return err
	}
	defer s.Close()

	linda.RegisterWorkers("print", func(args ...interface{}) error {
		fmt.Println(args...)
		return nil
	})
	if err := linda.Init(linda.Config{
		Queue: "examples", Timeout: 120, Interval: 250 * time.Millisecond,
		PollerNum: 2, WorkerNum: 8,
	}, b, s); err != nil {
		return err
	}
	defer linda.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			linda.Quit()
		case <-done:
		}
	}()
	return linda.Run()
}
```

`NewBroker` and `NewSaver` also accept `postgres://` and `postgresql://`. Each
call opens its own pool, so the same URL twice, or a Redis URL paired with a
PostgreSQL URL, stays two independent drivers. `Enqueue` saves and then publishes.
Workers save and then acknowledge or reschedule. That is the right construction
for Redis/Redis and for mixed pairs. [`examples/mixed`](../examples/mixed/main.go)
publishes through a Redis broker and a PostgreSQL saver.

Use `NewPostgres` only when both sides are PostgreSQL and the saved job and the
queue ID should commit together. Pass `store.Broker()` and `store.Saver()` from
that one store to `Enqueue` and `Init`, and close the store after `Run` returns.
[`examples/postgres`](../examples/postgres/main.go) and
[`example/postgres`](../example/postgres/main.go) take that path: a failed publish
does not leave a saved job without a queue entry, and a failed completion does
not leave a new saved state beside a still-queued ID. The transaction still
covers only Linda's tables. Handler side effects stay the application's concern,
and handlers remain idempotent. See [when to share a store](postgresql.md#same-constructors-as-redis).

### Configuration

| Field | Unit | Requirement and effect |
| --- | --- | --- |
| `Queue` | String | Required and nonblank; one queue per runtime. `Init` also checks the broker's optional naming rules. |
| `Timeout` | Seconds | Positive reservation lifetime, including time waiting for a worker, handler execution and result persistence. |
| `Interval` | `time.Duration` | Positive pause after an empty or unsuccessful poll. Backlogged queues are consumed continuously. |
| `PollerNum` | Count | Zero defaults to one; negative values are rejected. |
| `WorkerNum` | Count | Positive number of concurrent workers. |
| `RetryDelay` | `time.Duration` | Whole seconds. Zero keeps the 300 second retry delay. A negative value or a fractional second is rejected. |
| `OnExhausted` | Function | Called after a one-shot job reaches `Retry` and that terminal state has been saved and acknowledged. Nil keeps the historical behavior. |
| `LeaseRenew` | `time.Duration` | Zero disables renewal. A positive interval must be shorter than `Timeout` and requires `LeaseRenewer`. |

The URL `timeout` is a separate connection/storage timeout in **milliseconds**,
with a default of `1000`. PostgreSQL bounds each operation, including pool
acquisition, with this timeout. Redis applies it to connection establishment and
network reads/writes; a shorter caller context can cancel context-aware methods.

A reservation lifetime does not terminate a handler. Choose it above the
expected total delivery duration, including result persistence. Actual execution
time also depends on polling, worker availability and backend latency.

`LeaseRenew` extends a live token lease for the whole time the worker holds it:
reading the saved record, running the handler, and saving the result. The first
renewal is scheduled for the earlier of `LeaseRenew` and half the time remaining
until `ExpiresAt`, so a reservation that is already partly consumed is extended
before it expires. Later renewals use the expiry returned by the broker. Each
renewal requests a new lease of `Timeout` seconds and keeps the same token.
Renewal stops when the attempt finishes or the broker returns `ErrLeaseLost`.
Any other error is logged and retried until one of those happens. A lost lease
does not cancel the handler: delivery stays at least once. `Init` enables this
only for a concrete PostgreSQL broker or a broker that implements `LeaseRenewer`
itself. Embedding `*PostgresBroker` does not inherit renewal, and a Redis broker
cannot renew; `Init` rejects the interval in both cases. The default remains a
fixed lease.

## Scheduling and saved state

A job with `Period == 0` is a one-shot job. A successful attempt is acknowledged
regardless of `Retry`. After a failed attempt, Linda increments `State.Retries`
and applies this rule:

| Consecutive failures | Result |
| --- | --- |
| Below `Retry` | Schedule another attempt after `RetryDelay`, or after 300 seconds when that delay is zero. |
| At or above `Retry` | Acknowledge the job and retain its final state. |

`Retry: 3` allows three failed attempts in total. `Retry: 0` and `Retry: 1` stop
after the first failure. The delay before the next one-shot attempt is 300
seconds unless `Config.RetryDelay` is a positive whole number of seconds.
Periodic jobs ignore that delay and use `Period`. Handler errors, recovered
panics and missing registered handlers all count as failures. A worker continues
processing other jobs after any of these failures.

`OnExhausted` runs on the worker after the terminal acknowledgment succeeds. It
does not run when acknowledgment fails, so a later recovery can finish that
transition and invoke the callback then. The callback receives a copy of the
saved job and may run on several workers at once. It must return quickly. A
panic is logged and does not stop the worker. Linda does not publish a second
queue for dead letters: the saved record remains, and the callback can enqueue
a new ID on another queue if the application wants one. Reusing the exhausted
ID is rejected by stores that treat the ID as still present.

A job with `Period > 0` schedules its next delivery after `Period` seconds,
including after a failure; `Retry` does not stop periodic execution. The delay is
measured when the queue transition occurs and provides a fixed delay between
attempts.

| State field | Update |
| --- | --- |
| `RunTimes` | Increments after a successful handler call. It counts successes, not all attempts. |
| `LastRunAt` | Records the latest successful handler execution time. |
| `Retries` | Counts consecutive failures and resets to zero after success. |

Independent backends save state before changing the queue. Shared PostgreSQL
views commit both changes together. A persistence failure leaves the reservation
for timeout recovery. If an exhausted one-shot job was saved but acknowledgment
failed, redelivery retries only the acknowledgment. Successful jobs can run again
if acknowledgment fails; handlers still need idempotence.

Completed records remain in the saver until `Saver.Delete` removes them. Deleting
a saved record does not remove its queue entry. Perform retention cleanup after
the logical job has finished and is no longer pending.

## Queue inspection and cancellation

`linda.QueueStats(ctx, broker, queue)` asks a `QueueInspector` for a logical
snapshot. Ready means claimable now, including due delayed entries and expired
reservations. Reserved means a live lease or, on Redis, a reserved ID whose
score is still in the future. Delayed means not yet due. Redis uses the client
clock already used by migration. PostgreSQL uses the database clock. The counts
are entries and can include duplicate Redis IDs. The call does not migrate or
reserve, and the snapshot can be stale by the time the caller acts on it.

`linda.Cancel(ctx, broker, queue, id)` removes ready and delayed entries for
that ID and reports whether it removed any. A live reservation is not removed,
so the worker currently running the job can still acknowledge or reschedule it.
Cancel does not delete the saved record. On PostgreSQL an expired lease is
claimable, so cancel deletes that row. On Redis an expired reservation stays in
the reserved set until migration; cancel leaves it there.

Brokers that do not implement these capabilities return an error from the
helpers. Direct driver methods are also available.

## Shutdown and runtime ownership

`Run` blocks until shutdown and rejects a second concurrent call with
`ErrAlreadyRunning`. `Quit` requests shutdown without waiting and is safe to call
repeatedly. Use `Quit` inside a handler. `Close` requests shutdown, waits for the
runtime to stop and closes its driver views; calling it from a handler would
prevent that handler from draining.

Shutdown proceeds in this order:

1. Stop polling; cancel in-progress lease-aware reservations.
2. Close the dispatch channel after all pollers have exited.
3. Let workers finish active reads, handlers and persistence/queue transitions.
4. Close the broker and saver views.

Legacy polling calls retain their driver's timeout behavior. An undelivered
reservation is left for expiry recovery. Active handlers must return for
shutdown to finish; Linda does not forcibly interrupt them.

`Init` binds one broker, one saver and the dispatch plan for that pair. The plan
records whether this exact value is a concrete Redis or PostgreSQL driver, or a
broker that declares lease and renewal methods itself. Wrappers that only embed
a built-in driver stay on `Reserve`, `MigrateExpiredJobs`, `Delete` and `Release`,
so their overrides run. A second `Init` while that runtime exists keeps the
original broker, saver, configuration and plan. After shutdown, initialize again
with open drivers. For a shared PostgreSQL store, the application closes the
store after `Run` returns; runtime shutdown detaches its views without closing
the store's shared pool.

## Delivery and recovery

Delivery is **at least once**. A process can perform an external side effect and
stop before persisting its result. A reservation can also expire while its
handler is still running. Lease tokens protect PostgreSQL acknowledgments and
shared-store state changes; they do not undo external effects or stop an older
handler. Use idempotency keys or equivalent application-level coordination for
those effects.

| Failure boundary | Behavior and recovery |
| --- | --- |
| Independent save succeeds, publish fails | The saved job may have no queue entry. Inspect queue state before republishing, especially after a connection error. |
| Shared-store enqueue fails before commit | Both inserts roll back. Duplicate IDs return `ErrJobExists` and preserve existing data. |
| Handler finishes, result save fails | The reservation remains eligible for later recovery; external effects may repeat. |
| Independent result save succeeds, queue transition fails | Saved state remains. Recovery may execute the handler again, except for an exhausted one-shot job. |
| PostgreSQL completion has an expired or replaced token | `ErrLeaseLost`; transactional `Finish` changes neither saved state nor queue state. |
| A transaction's `COMMIT` response is lost | The outcome may be unknown. Inspect saved data and queue/lease state before retrying. |

Redis/Redis and mixed Redis/PostgreSQL pairs always take the independent rows
above. Only views from one `NewPostgres` store take the shared-store rows.
Acknowledgment protection still follows the broker: a Redis broker deletes by
job ID, and a PostgreSQL broker checks a live lease token even when its saver is
Redis. A shared store cannot join an application's independently opened SQL
transaction. Its atomic operations cover Linda's own job and queue tables. If a
handler changes other systems, coordinate their delivery and idempotence in the
application.

### Error matching

Use `errors.Is` for portable errors:

| Error | Meaning |
| --- | --- |
| `ErrJobNotFound` | No saved record. Redis exposes this through `GetContext`; legacy `RedisSaver.Get` preserves exact `redis.ErrNil`. |
| `ErrJobExists` | PostgreSQL enqueue or publish conflicts with an existing record or pending queue entry. |
| `ErrLeaseLost` | PostgreSQL acknowledgment, release or finish no longer owns a live lease. |
| `ErrNotConnected` | A built-in driver/view is uninitialized or closed, or its store is closed. |

Storage errors and handler errors have different paths: explicit storage calls
return errors, while the worker logs handler and completion failures. `Run`
returns runtime setup errors and does not aggregate per-job failures.
