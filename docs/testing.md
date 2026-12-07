# Development and testing

[Documentation](README.md) · [Architecture](architecture.md)

Run commands from the repository root with Go 1.27 or newer. The recommended
toolchain and CI version are Go 1.27.4.

## Unit tests and checks

```sh
go mod download
go mod verify
go mod tidy -diff
go test -mod=readonly ./...
go test -mod=readonly -race -shuffle=on -timeout=120s ./...
go vet ./...
go build ./...
```

Without `LINDA_REDIS_URL` and `LINDA_POSTGRES_URL`, the tests require no external
services. Redis unit tests start isolated miniredis servers with Lua support;
PostgreSQL integration tests skip. If your shell already exports either variable,
unset it to select this mode.

Check formatting and whitespace without traversing local dependency caches:

```sh
gofmt -l *.go backend internal example examples
git diff --check
```

The formatting command should print no paths. `go build ./...` also compiles all
runnable examples.

## Integration tests

Use a local or dedicated test database. The environment variables opt into the
real-service cases; a configured but unreachable server causes a test failure.

| Variable | Enabled coverage | Test isolation |
| --- | --- | --- |
| `LINDA_REDIS_URL` | Real Redis Lua, persistence, queue transitions and runtime processing. | Unique job/queue keys, cleaned up without `FLUSHDB`. |
| `LINDA_POSTGRES_URL` | PostgreSQL driver, shared contracts, factory/runtime behavior and mixed Redis/PostgreSQL pairs. | Unique temporary schemas, dropped during cleanup. |

Mixed-backend runtime tests use an in-process Redis instance, so they run with
only the PostgreSQL variable set. To test both real services:

```sh
LINDA_REDIS_URL='redis://localhost:6379/0?timeout=5000' \
LINDA_POSTGRES_URL='postgres://linda:password@localhost:5432/jobs?sslmode=disable&timeout=5000' \
  go test -mod=readonly -race -shuffle=on -count=3 -timeout=120s ./...
```

The PostgreSQL database and role must already exist. The role needs permission to
create and drop test schemas and their tables/indexes. Connection-loss tests
terminate a session belonging to their own role, identified by its PID, database
and unique application name; use a role allowed to terminate its own sessions.
The tests do not require preexisting Linda tables or migrate the `public` schema.

PostgreSQL regressions cover concurrent claims and competing completions, token
replacement, expiry during lock waits, duplicate rollback, cancellation during
enqueue and finish, server connection termination, original-pool recovery,
configuration, schema quoting and eligibility index use. Redis regressions cover
caller cancellation/deadlines, TLS and AUTH/SELECT setup, configured network
timeouts, script cache reload and pool recovery.

### Targeted runs

Run the real Redis integration case at the root:

```sh
LINDA_REDIS_URL='redis://localhost:6379/0' \
  go test -mod=readonly -run '^TestRedisIntegration$' -v .
```

Run PostgreSQL driver regressions:

```sh
LINDA_POSTGRES_URL='postgres://linda:password@localhost:5432/jobs?sslmode=disable&timeout=5000' \
  go test -mod=readonly -race -shuffle=on -timeout=120s ./backend/postgres
```

For cross-driver contracts, factories and runtime integration, run `./...` so the
root tests are included.

## Continuous integration

The [Go workflow](../.github/workflows/go.yml) is configured with two service pairs:

| Redis | PostgreSQL | Go |
| --- | --- | --- |
| 7 | 16 | 1.27.4 |
| 8 | 18 | 1.27.4 |

Each job verifies dependencies and module consistency, checks source formatting,
runs `go vet`, runs all tests with the race detector and shuffled order, and builds
all packages and examples. A local run against one pair does not verify the
other matrix entry.

## Benchmarks

Run the Redis driver workloads against miniredis:

```sh
go test -run '^$' -bench . -benchmem ./backend/redis
```

Set `LINDA_REDIS_URL` to add the same workloads against real Redis:

```sh
LINDA_REDIS_URL='redis://localhost:6379/0' \
  go test -run '^$' -bench . -benchmem ./backend/redis
```

Benchmarks cover publish/reserve/acknowledge, saver put/get, bounded migration
with different backlog sizes, and the poll cycle. They use unique keys and clean
up their own data. Miniredis timings include the Go server and Lua interpreter
overhead; measure throughput and latency against a representative Redis
deployment before making capacity decisions.

`BenchmarkRedisPollCycle` compares the historical poll sequence
(`MigrateExpiredJobs` plus `Reserve`) with `ReserveReady`, which does both in
one script. The Linda poller uses `ReserveReady` for a concrete Redis broker.
Wrappers keep the separate calls so their overrides run. The workload also
pushes and acknowledges one ID, and leaves one future delayed ID in place so
migration inspects a sorted set. Compare `separate` and `combined`
sub-benchmarks.
