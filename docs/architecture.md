# Architecture and driver extension

[Documentation](README.md) · [Runtime](runtime.md) · [Testing](testing.md)

The root `linda` package owns the runtime, workers, handler registration, connection
factories and compatibility API. Storage implementations depend on `backend` and
do not import the runtime, avoiding dependency cycles when adding drivers.

```mermaid
flowchart TD
    App[Application] --> Runtime[linda runtime and factories]
    App --> Drivers[Independent driver packages]
    Runtime --> Drivers
    Runtime --> Contract[backend contracts and job model]
    Drivers --> Contract
```

## Package layout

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
├── docs/                     Runtime, driver, operations and testing guides
├── example/                  Original Redis and PostgreSQL examples
├── examples/                 Enqueue-based programs and demo recordings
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

### Wrapping a driver

`Init` is the application-facing binding. Pass the broker and saver once; that
runtime keeps those values and the capability plan derived from them. It does
not swap drivers, and it does not look the broker up again when a poller or
worker starts.

Workers keep calling `Saver.Get`/`Put` for independent persistence. Built-in methods
delegate to their context implementations with a background context and the
configured timeout. This preserves existing adapters that embed a driver and
override the original methods: automatically calling newly promoted context
methods would bypass those overrides. When using the new `Enqueue` helper or
calling context methods directly, adapters must also implement the corresponding
context methods to apply their transformations or hooks.

The same rule applies to broker shortcuts. `ReserveReady` runs only when the
value passed to `Init` is a concrete `*RedisBroker`. A wrapper that embeds
`*RedisBroker` and overrides `Reserve` or `MigrateExpiredJobs` is polled through
those methods, even if `ReserveReady` is promoted or the wrapper also defines it.
`LeaseBroker`, `LeaseRenewer` and `AtomicWith` are selected for a concrete
`*PostgresBroker`, and for any other type that declares the capability itself.
They are not selected merely because a built-in broker is embedded. A wrapper
that needs the fast path or token leases should pass the concrete driver, or
hold it in a named field and implement the capability methods it intends to
expose.

`AtomicWith` is an explicit compatibility decision. A wrapper must only expose an
atomic coordinator if that coordinator preserves the wrapper's persistence
semantics as well as sharing the transaction resource. Matching URLs or promoted
methods alone do not establish a safe transactional pair.

A broker wrapper that changes queue naming must also override `ValidateQueue` if
it inherits that method. Linda uses this optional capability before initialization
or publishing, so its rules must match the wrapper's actual routing behavior.

## Adding a driver

1. Add a package under `backend/<driver>` and import `backend` for the shared types.
2. Implement the original `backend.Broker` and/or `backend.Saver` interfaces.
   Methods must support concurrent pollers/workers; bound network/database calls.
3. Register constructors through `linda.RegisterBrokerFactory` and
   `linda.RegisterSaverFactory`. Each constructor should return a new driver.
4. Reuse `internal/backendtest.Run` for in-repository tests and add storage-specific
   integration tests for locking, transactions and lifecycle behavior. Go's
   `internal` import boundary prevents external driver modules from importing this
   helper; use the public contracts and equivalent behavior checks there.
5. Implement optional capabilities when supported by the storage system.

| Capability | Runtime behavior |
| --- | --- |
| `QueueValidator` | `Init` and `Enqueue` check backend-specific queue names before taking ownership or writing data. |
| `ContextSaver` | `Enqueue` uses cancellable saves; explicit callers can also read/write with context. |
| `ContextBroker` | `Enqueue` uses cancellable publish operations. |
| `LeaseBroker` | Pollers forward full reservations; workers acknowledge/release using the token. |
| `AtomicBroker` | A coordinator returned by `AtomicWith(saver)` provides transactional enqueue and finish. |
| `QueueInspector` | `QueueStats` reports logical ready, reserved and delayed depth without changing membership. |
| `JobCanceler` | `Cancel` removes ready and delayed entries for one ID. A live reservation is left in place, and the saved record is not deleted. |
| `LeaseRenewer` | `RenewLease` extends a live token lease and keeps the token. Linda calls it only when `Config.LeaseRenew` is positive and the broker is a concrete PostgreSQL broker or declares `LeaseRenewer` itself. |
| `ReserveReadyBroker` | `ReserveReady` migrates due IDs and reserves one ready ID in one round trip. The poller uses it only for a concrete `*RedisBroker`. |

`QueueValidator.ValidateQueue` must perform no I/O and leave backend state
unchanged. Brokers with storage-specific naming restrictions can implement it to
reject invalid requests before a saver is called. Redis reserves the `:reserved`
and `:delayed` suffixes; these restrictions do not apply to independent savers.
Drivers must also validate their direct operations.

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

## Capability selection

Publishing and worker completion select capabilities independently:

1. `Enqueue` validates the request, then asks `AtomicBroker.AtomicWith(saver)` for
   a shared coordinator. If present, it calls only `AtomicBackend.Enqueue`.
2. Otherwise it saves through `ContextSaver` when available, then publishes
   through `ContextBroker` when available. Legacy methods are the fallback.
3. Pollers use `LeaseBroker.ReserveLease` when the Init plan selected it, and
   pass the complete reservation to workers. A concrete `*RedisBroker` migrates
   and reserves with `ReserveReady`. Every other broker, including one that
   embeds `*RedisBroker`, keeps the separate migration/reserve path.
4. Workers use transactional `Finish` only when both the lease capability and a
   shared coordinator are available. Other workers save first, then acknowledge
   or reschedule through the appropriate lease or legacy method.

An error from a selected atomic operation is returned or logged without retrying
through separate operations. This preserves the transaction's failure boundary.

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
