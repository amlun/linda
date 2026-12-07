# Package layout and driver extension

The root `linda` package owns the runtime, workers, handler registration, connection
factories and compatibility API. Storage implementations depend on `backend` and
do not import the runtime, avoiding dependency cycles when adding drivers.

```text
linda/
├── backend/                  Shared contracts, job model and portable errors
│   ├── backend.go            Broker/Saver and optional capabilities
│   ├── job.go                Job, Payload and State
│   ├── redis/                Redis implementation, unit tests and benchmarks
│   └── postgres/             PostgreSQL pools, transactions, leases and tests
├── internal/
│   ├── driverutil/           Common URL timeout parsing
│   └── backendtest/          Reusable Broker/Saver behavior tests
├── docs/                     Architecture and PostgreSQL usage/operations
├── example/                  Runnable Redis and PostgreSQL examples
├── .github/workflows/        Redis/PostgreSQL test matrix
├── broker.go, saver.go       Root aliases and driver factory registration
├── redis.go, postgres.go     Built-in driver aliases and constructors
├── job.go, backend.go        Compatibility aliases for shared types
├── enqueue.go                Capability-aware publishing API
└── linda.go, poller.go,
    worker.go                 Runtime and task execution
```

Tests live next to the implementation they exercise. Driver tests and benchmarks
move with their driver. Cross-driver contract tests and runtime integration tests
remain at the root. `internal/backendtest` exercises shared behavior rather than
requiring PostgreSQL to emulate Redis's physical queue layout.

## Compatibility

Existing `linda.Job`, `Payload`, `State`, `Broker`, `Saver`, `RedisBroker` and
`RedisSaver` names are type aliases. Existing method sets and Redis key formats
remain available, including the exported Lua constants. The original custom
registration APIs remain supported. Root imports continue to register built-in
URL schemes without requiring side-effect imports.

New applications can import `github.com/amlun/linda/backend/redis` or
`github.com/amlun/linda/backend/postgres` directly when they only need storage.
The PostgreSQL driver can be used with the shared `backend.Job` model without
importing the Linda runtime.

## Adding a driver

1. Add a package under `backend/<driver>` and import `backend` for the shared types.
2. Implement the original `backend.Broker` and/or `backend.Saver` interfaces.
   Methods must support concurrent pollers/workers; bound network/database calls.
3. Register constructors through `linda.RegisterBrokerFactory` and
   `linda.RegisterSaverFactory`. Each constructor should return a new driver.
4. Reuse `internal/backendtest.Run` in this repository and add storage-specific
   integration tests for locking, transactions and lifecycle behavior.
5. Implement optional capabilities when supported by the storage system.

| Capability | Runtime behavior |
| --- | --- |
| `ContextSaver` | `Enqueue` uses cancellable saves; explicit callers can also read/write with context. |
| `ContextBroker` | `Enqueue` uses cancellable publish operations. |
| `LeaseBroker` | Pollers forward full reservations; workers acknowledge/release using the token. |
| `AtomicBroker` | A coordinator returned by `AtomicWith(saver)` provides transactional enqueue and finish. |

`LeaseBroker.ReserveLease` must handle delayed readiness and expired leases itself;
Linda skips the legacy `MigrateExpiredJobs` hook for this capability. A successful
empty poll returns a zero reservation. Nonempty reservations must include the
requested queue and a nonempty token. Every claim needs a new token, even for the
same job ID. Acknowledgment and rescheduling must reject expired/superseded tokens
with `backend.ErrLeaseLost`.

`AtomicBroker.AtomicWith` must only return a coordinator for a compatible shared
transaction resource. Matching URLs alone are insufficient. Transactional `Finish`
must validate ownership before committing either saved state or a queue change.
Linda never falls back to separate writes after an atomic operation fails. Runtime
transactional completion also requires `LeaseBroker`, so no token is discarded.

The publisher saves before enqueueing for independent backends. Such combinations
cannot provide atomic state/queue transitions. Drivers should expose portable
errors with `errors.Is` where possible; callers of legacy Redis `Get` retain its
exact `redis.ErrNil` behavior, while `GetContext` also matches `ErrJobNotFound`.

Workers keep calling `Saver.Get`/`Put` while draining an attempt. Built-in methods
delegate to their context implementations with a background context and the
configured timeout. This preserves existing adapters that embed a driver and
override the original methods: automatically calling newly promoted context
methods would bypass those overrides. When using the new `Enqueue` helper or
calling context methods directly, adapters must also implement the corresponding
context methods to apply their transformations or hooks.

## Resource ownership and shutdown

`Init` captures its broker, saver and configuration. `Run` uses reservation channels
internally and keeps the original driver interfaces as compatibility contracts.
`Quit` cancels polling operations on lease-aware drivers; it does not cancel active
handler execution or result writes. Workers drain before backend views close.
Legacy calls without context support retain their driver's timeout behavior.

A PostgreSQL `Store` owns its shared pool. Its broker/saver views close independently
and do not close the store. Standalone `Connect`-created drivers own and close their
own pools. This prevents runtime closure of one view from shutting down resources
still used by its sibling or by an application publisher.

See [PostgreSQL usage and guarantees](postgresql.md) for migrations, duplicate
semantics, indexes and storage-specific delivery limits.
