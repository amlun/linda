# Redis

[Documentation](README.md) · [Runtime](runtime.md) · [PostgreSQL](postgresql.md)

The Redis driver uses Redigo connection pools and Lua scripts to manage ready,
reserved and delayed job IDs. The broker and saver can be used together or paired
with independent backends. Saving a record and changing its queue state are
separate Redis operations.

## Connections

Root factories recognize both `redis://` and `rediss://`:

```go
func connectRedis(rawURL string) (linda.Broker, linda.Saver, error) {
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

The caller closes both returned drivers after use. A runtime closes the views
passed to `Init` after its workers drain. Each factory call creates an independent
pool. Direct users can import `github.com/amlun/linda/backend/redis` and initialize
zero-value `Broker` or `Saver` values with `Connect`.

| URL | Use |
| --- | --- |
| `redis://localhost:6379/0?timeout=1000` | Local Redis, database 0. |
| `redis://:password@localhost:6379/1` | Password authentication and database 1. |
| `rediss://worker:password@redis.example.com:6379/1?timeout=2000` | TLS, ACL user authentication and database selection. |

Percent-encode reserved characters in credentials, or construct a URL with
`net/url`. Database numbers must be nonnegative integers. The optional `timeout`
is a positive integer in milliseconds, defaults to `1000`, and bounds connection
setup and network reads/writes. A direct `Connect(rawURL, timeout)` call uses its
explicit duration; a Linda timeout query parameter must still be valid if present.

Connection setup verifies a `PING` and reports connection, TLS, authentication and
database selection failures. A failed reconnect leaves the previous pool usable.
Closing a nil or uninitialized driver is safe; `Connect` can initialize it again.

## Context and errors

`PushContext`, `LaterContext`, `PutContext`, `GetContext` and `DeleteContext` accept
caller contexts. Cancellation also applies to pool acquisition, TLS setup,
authentication, database selection and idle-connection health checks.

| Condition | Returned error |
| --- | --- |
| Caller cancellation | Matches `context.Canceled`. |
| Caller deadline expires before a configured network timeout | Matches `context.DeadlineExceeded`. |
| A configured network timeout expires first | Retains its network error type and timeout information. |
| Redis rejects a command | Retains `redis.Error`. |
| Missing record through `RedisSaver.Get` | Exact `redis.ErrNil`, preserving legacy direct comparisons. |
| Missing record through `GetContext` | Matches both `backend.ErrJobNotFound` and `redis.ErrNil` using `errors.Is`. |

An operation can reach Redis before the caller observes cancellation or a lost
reply. Inspect state before retrying a publish whose outcome is uncertain. The
legacy reservation/migration/acknowledgment methods retain their own configured
network timeouts and do not add caller-context parameters.

## Queue and persistence model

Redis keys retain their original formats:

| Purpose | Key format | Redis type |
| --- | --- | --- |
| Ready IDs | `queue:<queue>` | List |
| Reserved IDs | `queue:<queue>:reserved` | Sorted set; score is expiry time. |
| Delayed IDs | `queue:<queue>:delayed` | Sorted set; score is next eligible time. |
| Saved job | `linda:job:<id>:info` | String containing the complete JSON record. |

Queue names must be nonempty and must not end with the exact lowercase suffixes
`:reserved` or `:delayed`. For example, the ready list for `emails:reserved` would
share `queue:emails:reserved` with the reserved sorted set for `emails`, causing
Redis `WRONGTYPE` errors. Colons elsewhere remain supported, including
`emails:priority` and `emails:reserved:priority`.

`Broker.ValidateQueue` checks these rules without connecting. `Init` checks them
before taking ownership of drivers, and `Enqueue` checks them before saving or
publishing, including with a non-Redis saver. Direct broker operations also reject
invalid names before contacting Redis; `MigrateExpiredJobs` logs the validation
error and returns because its legacy signature has no error result.

These suffix rules apply to the Redis broker. A Redis saver paired with a
PostgreSQL broker can still store jobs whose queue names end in either suffix.
Existing keys keep their formats. If an existing queue uses a conflicting name,
move its pending jobs to a nonconflicting queue and update their saved `Job.Queue`
values before upgrading; the driver does not rename or delete existing keys.

`Push` appends an ID to the ready list; `Later` adds a delayed ID. `Reserve` pops
the next ready ID and, for a positive timeout, records its reservation.
`Reserve(queue, 0)` consumes a ready ID without creating a reservation. Empty
queues return an empty ID and no error.

`Delete` acknowledges a reserved ID. `Release` moves an ID to the delayed set.
`MigrateExpiredJobs` returns due delayed and expired reserved IDs to the ready
list. Each invocation moves at most 100 IDs from each source, preserving
score/member order within the source and placing them after existing ready IDs.
Eligibility timestamps use the client clock; keep consumer clocks synchronized.

`ReserveReady` performs that migration and then reserves one ready ID in a
single round trip. It follows the same batch size, order and zero-timeout rule
as `MigrateExpiredJobs` followed by `Reserve`. Linda's poller uses it only when
the bound broker is a concrete `*RedisBroker`. A wrapper that embeds that type
is polled with `MigrateExpiredJobs` and `Reserve`, so overrides of those methods
still run. Direct callers can keep using either API. A wrong-type ready list
fails before a delayed or reserved ID is removed. As with the original scripts,
Redis does not roll back earlier successful calls in the same script.

`QueueStats` reports logical depth with `LLEN` and `ZCOUNT` and does not change
keys. Due delayed IDs and expired reservations count as ready. `Cancel` removes
every ready copy of an ID and its delayed member. It does not remove a
reservation, including one that has already expired, and it does not delete the
saved record. Both methods accept a context and use the same deadline behavior
as the other context commands.

Lua scripts use `EVALSHA` and reload transparently after a script cache miss.
Connections idle for at least one minute receive a health check when borrowed;
hot connections do not receive a `PING` on every operation.

`Saver.Put` replaces the saved JSON record for its ID; it does not publish.
`Saver.Delete` removes only the saved record. Stored routing fields must be
nonempty valid UTF-8, and period/retry values must be nonnegative. JSON encoding
preserves all job fields, while argument values follow standard JSON decoding
rules described in the [runtime guide](runtime.md#job-fields).

## Delivery and compatibility

The Redis broker acknowledges by ID and does not implement token-based leases.
An older worker can acknowledge an ID that another consumer has recovered after
timeout. Configure reservation lifetimes for the expected delivery duration and
make handlers idempotent. Redis durability depends on the server's persistence
and replication configuration.

Publishing the same ID repeatedly can create duplicate ready entries; Linda
does not deduplicate Redis publications. `Enqueue` saves first, then publishes.
A failure between those steps can leave saved data without a queued ID. A worker
also saves before acknowledging or rescheduling. See
[delivery and recovery](runtime.md#delivery-and-recovery) for these failure windows.

Root `linda.RedisBroker` and `linda.RedisSaver` remain aliases, and Redis key and
Lua constants remain exported. Existing custom savers that override `Get` and
`Put` continue to receive those worker calls. Adapters using `Enqueue` must also
implement matching context methods if they need to transform those new API calls;
see [driver compatibility](architecture.md#compatibility).

## Examples and testing

From a repository checkout, the programs under [`examples/`](../examples/README.md)
publish with `Enqueue` and exit after the job runs. `examples/redis` prints one
job, `examples/delayed` waits out a two-second delay, and `examples/retry` fails
once and succeeds after `RetryDelay`. With local Redis at `localhost:6379`:

```sh
go run ./examples/redis
go run ./examples/delayed
go run ./examples/retry
```

The original [consumer](../example/print_args/main.go) still runs until a signal:

```sh
go run ./example/print_args
```

Publish the [example job](../example/push_jobs/main.go) once from another terminal:

```sh
go run ./example/push_jobs
```

These legacy examples use queue `test`, ID `1`, handler `printArgs` and a 60-second
period. The consumer runs until a shutdown signal; avoid publishing the same ID
again while it is active. The [README quick start](../README.md#quick-start)
shows a one-shot job using `Enqueue`.

Unit tests use isolated miniredis servers. To include the real Redis integration
case, set `LINDA_REDIS_URL`; it uses unique keys and never calls `FLUSHDB`. See
[development and testing](testing.md) for exact commands and benchmarks.
