# PostgreSQL

[Documentation](README.md) · [Runtime](runtime.md) · [Redis](redis.md)

Linda includes PostgreSQL broker and saver drivers built on pgx. The drivers use
short database transactions; a handler runs after the reservation transaction has
ended. The configured CI matrix includes PostgreSQL 16 and 18.

## Same constructors as Redis

`NewBroker` and `NewSaver` accept `postgres://` and `postgresql://` as well as
`redis://` and `rediss://`. Pass the results to `Enqueue` and `Init` exactly as
in the Redis quick start. Each call opens a pool of its own, including two calls
with the same URL. Saving and publishing stay separate operations, and so do
saving a result and acknowledging or rescheduling it.

```go
func connect(brokerURL, saverURL string) (linda.Broker, linda.Saver, error) {
	b, err := linda.NewBroker(brokerURL)
	if err != nil {
		return nil, nil, err
	}
	s, err := linda.NewSaver(saverURL)
	if err != nil {
		b.Close()
		return nil, nil, err
	}
	return b, s, nil
}
```

`brokerURL` and `saverURL` may be different schemes. A Redis broker with a
PostgreSQL saver, or a PostgreSQL broker with a Redis saver, is a normal pair.
[`examples/mixed`](../examples/mixed/main.go) runs the first of those. There is
no transaction across the two stores. A publish failure can leave a saved job
with no queue entry. A failed acknowledgement can leave the updated saver record
while the ID is still queued. Handlers stay idempotent. Acknowledgment
protection follows the broker.

Call `Migrate` on a standalone PostgreSQL broker or saver before the first
storage operation. Constructors do not create tables.

## Shared store

Use one store when both the broker and the saver are PostgreSQL and the saved
record and the queue ID should commit together. Independent PostgreSQL drivers
already provide lease-fenced acknowledgement; the shared store adds the
cross-record transaction. It is the wrong tool for a Redis broker or a Redis
saver, because those writes cannot join the PostgreSQL transaction.

This function publishes one job, processes it and drains before returning. It uses `context`,
`fmt`, `time` and the root `linda` package:

```go
func runPostgres(ctx context.Context, rawURL string) error {
	store, err := linda.NewPostgres(ctx, rawURL)
	if err != nil {
		return err
	}
	defer store.Close()

	// Perform explicitly during installation or a controlled deployment step.
	if err := store.Migrate(ctx); err != nil {
		return err
	}
	b, s := store.Broker(), store.Saver()
	defer b.Close()
	defer s.Close()

	job := &linda.Job{
		ID: fmt.Sprintf("email-%d", time.Now().UnixNano()),
		Queue: "emails", Retry: 3, CreatedAt: time.Now(),
		Payload: linda.Payload{Class: "sendEmail", Args: []interface{}{"hello"}},
	}
	if err := linda.Enqueue(ctx, b, s, job, 0); err != nil {
		return err
	}
	linda.RegisterWorkers("sendEmail", func(args ...interface{}) error {
		fmt.Println(args...)
		linda.Quit()
		return nil
	})
	if err := linda.Init(linda.Config{
		Queue: "emails", Timeout: 120, Interval: 250 * time.Millisecond,
		PollerNum: 2, WorkerNum: 8,
	}, b, s); err != nil {
		return err
	}
	defer linda.Close()
	return linda.Run()
}
```

`Enqueue` takes a delay in seconds; zero publishes immediately. It automatically
selects a transaction when `b` and `s` are views of the same store. The worker also
automatically commits saved execution state and acknowledgment or rescheduling in
one transaction. This transaction covers Linda's job document and queue entry.
`Store` does not expose a way to join an independently opened application
transaction; handler side effects require application-level idempotence.

If either write fails before commit, both changes roll back. A connection loss
while waiting for the `COMMIT` response can leave the caller unsure whether the
transaction committed; atomicity still holds. Inspect the saved ID and current
queue/lease state before deciding how to recover. Retrying a committed enqueue
returns `ErrJobExists`; retrying a committed finish returns `ErrLeaseLost`.

### Resource ownership

Closing a broker/saver view detaches that view. It does not close sibling views or
the caller-owned store. `Run` closes the views passed to `Init`; the caller must
still close the store. New views may be created while the store remains open.
`Store.Close` cancels pending database operations and closes the shared pool.
Do not close the store before graceful worker shutdown has finished.

A complete example publishes a job, runs it, and stops:

```sh
LINDA_POSTGRES_URL='postgres://linda:password@localhost:5432/jobs?sslmode=disable' \
  go run ./examples/postgres -migrate
```

`go run ./example/postgres -migrate` remains a supported entry point for this
flow.

Use `sslmode=disable` only for a local development connection. PostgreSQL's normal
TLS options are passed through to pgx.

## Connections and configuration

Both `postgres://` and `postgresql://` are accepted. For example:

```text
postgres://linda:password@localhost:5432/jobs?sslmode=disable&schema=linda&timeout=2000
```

Use TLS options appropriate to the deployment; `sslmode=disable` is intended for
the local examples. Normal pgx URL settings, such as `sslmode`, `connect_timeout`,
`application_name` and `pool_max_conns`, are supported. Ordinary pgx parameters
retain their original encoding and order: use `%20` for spaces, while `+` is a literal
plus. For example,
`application_name=linda%20worker` and
`options=-c%20statement_timeout%3D4000` pass through unchanged. Linda consumes two
extra query parameters before passing the URL to pgx:

| Parameter | Default | Meaning |
| --- | --- | --- |
| `timeout` | `1000` | Positive milliseconds, bounding connection establishment and each database operation. A shorter context deadline takes precedence. |
| `schema` | `public` | Existing schema containing Linda's tables. Identifiers are quoted, independently of `search_path`. |

Linda's own `schema` and `timeout` values use form-query decoding; encode a literal
plus in a schema name as `%2B`. This is separate from the pgx URI rules above.

Schema names must be nonempty valid UTF-8, contain no NUL, and fit PostgreSQL's
63-byte identifier limit. Duplicate `schema` or `timeout` parameters are rejected.
Job IDs and queue names must be nonempty valid UTF-8 without NUL and fit
PostgreSQL's B-tree index tuple limits. Use short routing fields and put larger
content in the payload. Oversized index keys return the original PostgreSQL
error; shared-store `Enqueue` rolls back both inserts. Delays and lease timeouts
are integer seconds fitting a Go `time.Duration` (about 292 years).

`Open`, `NewPostgres`, `NewBroker` and `NewSaver` verify connectivity but never
create schemas or tables. To use a separate namespace, create it once with your
deployment role, then run `Migrate` with `?schema=linda`:

```sql
CREATE SCHEMA linda AUTHORIZATION linda;
```

`Migrate` creates these tables and their index, and can be called repeatedly.
Concurrent migrations are serialized with a database advisory transaction lock.
Migration requires table/index creation privileges in the selected schema; normal
runtime connections use the existing objects.

| Table | Contents |
| --- | --- |
| `linda_jobs` | Job ID primary key, queue name, complete job document in a `json` column. |
| `linda_queue` | Queue/ID primary key, next eligible time, current lease token, insertion sequence. |

The queue index is `(queue, available_at, sequence)`. Eligibility uses database
time and an indexable range condition. Claiming a row changes `available_at` to
its lease expiry; releasing it changes the field to its next scheduled time.
Expired tasks can be claimed directly, so no separate migration sweep is needed.
There is intentionally no foreign key between the two tables, allowing the broker
and saver to use different storage systems. JSON payload strings may include an
escaped NUL; routing fields cannot.

### Deployment and migrations

Run `Migrate` with a deployment role before starting consumers. Opening a store
only verifies connectivity, so missing tables are reported by the first storage
operation. Runtime connections use schema `USAGE` and table `SELECT`, `INSERT`,
`UPDATE` and `DELETE` privileges. Grant access on the actual objects created in the
selected schema according to the deployment's role policy; runtime consumers do
not need schema creation privileges.

Keep migration ownership and credentials under application deployment control.
`Migrate` initializes the current tables/index idempotently; it does not provide
a versioned migration framework or repair an incompatible preexisting schema.

## Leases and delivery guarantees

Workers claim a task with `FOR UPDATE SKIP LOCKED` and receive a fresh random token
and expiry. The claim transaction ends before the handler begins. Multiple
consumers can claim different rows without waiting for one another's row locks.
Concurrent execution does not guarantee strict FIFO ordering.

`AckLease`, `ReleaseLease` and transactional `Finish` require the current token and
an unexpired lease. Expiry is checked with the current database clock after row
locks have been acquired, including a recheck after a saved-job lock wait. A stale
worker receives `ErrLeaseLost`; its transactional `Finish` saves no state and
cannot remove or reschedule another delivery. The client-side `ExpiresAt` value
is informational and does not authorize an acknowledgment. Internal transactions
explicitly use `READ COMMITTED`, independently of the connection's
`default_transaction_isolation`, so a replaced token discovered after a lock wait
consistently returns `ErrLeaseLost`.

Delivery remains **at least once**. A handler may perform an external side effect
before its lease expires or before the process crashes. A database transaction
cannot undo that external side effect. Use idempotent handlers and set
`Config.Timeout` above the longest expected execution time, including dispatch
wait.

`RenewLease` extends one live lease by a positive number of seconds and returns
the same token with the new database expiry. It locks the row and rechecks the
token and the database clock, so an expired or replaced lease returns
`ErrLeaseLost` and changes nothing. `Config.LeaseRenew` makes Linda call it for
the whole hold, from the saved-record read through result persistence, on a
concrete PostgreSQL broker. Embedding `*PostgresBroker` does not turn renewal
on. The interval must be shorter than `Timeout`. The first wait is the earlier
of that interval and half the time left on `ExpiresAt`. Each renewal asks for a
lease of `Timeout` seconds. A transient error is retried; `ErrLeaseLost` stops
renewal and does not cancel the handler.

`QueueStats` counts claimable rows, live leases and future unleased rows for one
queue. An expired lease counts as ready because it can be claimed directly.
`Cancel` deletes a row that is not held by a live lease, including an expired
one, and leaves the saved job in place. A live lease returns false and can still
be acknowledged.

The legacy `Reserve`/`Delete`/`Release` API remains available. `Reserve` with zero
timeout consumes an eligible ID directly. A positive timeout creates a lease but
returns only the ID. Legacy `Delete` and `Release` cannot distinguish delivery
attempts; use the lease methods for manual multi-consumer implementations. Linda's
runtime selects the lease methods automatically.

## Duplicates and saved records

Transactional `Enqueue` inserts a new job and queue entry. A duplicate saved ID or
pending `(queue, ID)` returns `ErrJobExists` and rolls back both inserts, preserving
existing data and leases. Completed saved records remain available; explicitly
delete a completed record before deliberately reusing its ID. Prefer a new ID for
each new logical job.

The independent saver `Put` API remains an upsert. Broker `Push` and `Later` reject
duplicate pending entries instead of resetting their lease or availability.
For independent broker/saver pairs, `linda.Enqueue` calls `Put` before publishing:
it can replace an existing saved document and then return `ErrJobExists` from the
queue insert. That earlier save is not rolled back. Use a shared store for
duplicate protection across both records, and use a new ID for each logical job.
Missing saved records return `ErrJobNotFound`. Match these errors with `errors.Is`.

| Error | Recovery meaning |
| --- | --- |
| `ErrJobNotFound` | The saved record is absent. Check publishing/retention state before handling a queued ID. |
| `ErrJobExists` | A queue insert or shared-store enqueue found a duplicate. Shared enqueue rolls back both writes; independent enqueue may already have replaced the saved record. |
| `ErrLeaseLost` | The attempt has expired, been replaced or already completed. Do not retry its state write through a separate saver. |
| `ErrNotConnected` | The driver/view or its owning store is closed or uninitialized. |

Wrapped PostgreSQL errors retain their SQLSTATE information. Shared enqueue also
matches `ErrJobExists` for a duplicate insert. An uncertain commit requires state
inspection even when a later retry returns `ErrJobExists` or `ErrLeaseLost`.

## Separate or mixed backends

These constructors create separate pools, even for identical URLs. This function
returns an independent pair; the caller closes both drivers:

```go
func connectPostgres(rawURL string) (linda.Broker, linda.Saver, error) {
	b, err := linda.NewBroker(rawURL)
	if err != nil {
		return nil, nil, err
	}
	s, err := linda.NewSaver(rawURL)
	if err != nil {
		b.Close()
		return nil, nil, err
	}
	return b, s, nil
}
```

They support the normal interfaces and lease checks, but cannot participate in
one transaction. Use the shared-store constructor for atomic enqueue and finish.
Standalone PostgreSQL drivers expose `Migrate(ctx)` too.

A PostgreSQL broker can be paired with a Redis saver, or a Redis broker with a
PostgreSQL saver. `linda.Enqueue` then saves first and publishes second. Failure
between those operations can leave saved data without a queue entry. Workers save
state before acknowledging or rescheduling, as in the original API. With a
PostgreSQL broker the acknowledgment is lease-protected, but a write to a separate
saver cannot be fenced by the PostgreSQL transaction. Such combinations require
idempotence and the same recovery planning as other independent backends.

Context methods allow callers to cancel database/Redis operations. During Linda
shutdown only polling is cancelled; in-flight handlers and result writes drain
before the driver views close. Third-party legacy drivers without context methods
retain their own timeout behavior.

## Operations

Keep `pool_max_conns` within the database connection budget, accounting for every
process and independent driver pool. The queue table is frequently updated and
deleted, so monitor autovacuum, table/index size and query latency. Remove retained
completed job documents according to the application's retention policy.
`LISTEN/NOTIFY` is not required; polling is the durable discovery mechanism.

Driver operation failures are returned to explicit callers. Runtime polling,
handler and completion failures are logged; `Run` does not aggregate them into
its return value. Use application monitoring for queue age, job state, handler
latency and persistent storage errors.

## Testing

Integration tests create unique temporary schemas and drop only those schemas.
The test role needs schema creation privileges. Connection-loss tests terminate
only their own blocked session, identified by PID, database, role and unique
application name, then verify rollback and recovery using the same pool.

```sh
LINDA_POSTGRES_URL='postgres://linda:password@localhost:5432/jobs?sslmode=disable&timeout=5000' \
  go test -mod=readonly -race -shuffle=on -timeout=120s ./...
```

Without `LINDA_POSTGRES_URL`, database integration tests skip; unit tests still run.
The suite covers shared Broker/Saver behavior, concurrent claims and competing
completions, stale lease rejection under different connection isolation defaults,
lock waits across expiry, rollback, cancellation, oversized routing index keys,
URL settings, connection termination, pool recovery and mixed-backend execution.
See the [testing guide](testing.md) for test-role requirements, targeted commands,
CI versions and benchmarks.
