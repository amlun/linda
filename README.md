# Linda

Background job processing for Go with Redis and PostgreSQL.

[![CI](https://github.com/amlun/linda/actions/workflows/go.yml/badge.svg)](https://github.com/amlun/linda/actions/workflows/go.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/amlun/linda.svg)](https://pkg.go.dev/github.com/amlun/linda)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

Linda is a Go library for publishing and processing background jobs. A **broker**
tracks ready, reserved and delayed job IDs; a **saver** stores their payloads and
execution state. Applications register Go functions as handlers and run concurrent
pollers and workers inside their own processes.

- Immediate and delayed publishing, periodic execution and failure retries.
- Redis and Redis over TLS, with the existing Redis API and key formats preserved.
- PostgreSQL reservations with lease tokens and concurrent `SKIP LOCKED` claims.
- Atomic enqueue and completion when broker and saver share a PostgreSQL store.
- Context-aware storage operations, graceful shutdown and extensible driver contracts.

Jobs use **at-least-once delivery**. Handlers must tolerate repeated execution;
transactions cover saved job state and queue changes, while external side effects
remain the application's responsibility.

[Quick start](#quick-start) · [Choose a backend](#choose-a-backend) ·
[Documentation](docs/README.md) · [API reference](https://pkg.go.dev/github.com/amlun/linda)

## Requirements and installation

Use **Go 1.27 or newer**. The recommended toolchain is **Go 1.27.4**.
For an application using Go Modules:

```sh
go get github.com/amlun/linda
```

Applications need a Redis or PostgreSQL server. The configured CI matrix pairs
Redis 7 / PostgreSQL 16 and Redis 8 / PostgreSQL 18. Unit tests require no external
services; database integration tests are enabled through environment variables.

## Quick start

![Linda processing one Redis job](examples/videos/quickstart.gif)

The following program publishes one job to Redis, processes it and exits after
saving the result. Start Redis at `localhost:6379`, save the program in an
application module and run it with `go run .`:

```go
package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/amlun/linda"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	const redisURL = "redis://localhost:6379/0?timeout=1000"
	b, err := linda.NewBroker(redisURL)
	if err != nil {
		return err
	}
	defer b.Close()
	s, err := linda.NewSaver(redisURL)
	if err != nil {
		return err
	}
	defer s.Close()

	linda.RegisterWorkers("print", func(args ...interface{}) error {
		fmt.Println(args...)
		linda.Quit()
		return nil
	})
	job := &linda.Job{
		ID: fmt.Sprintf("example-%d", time.Now().UnixNano()),
		Queue: "examples", Retry: 3, CreatedAt: time.Now(),
		Payload: linda.Payload{Class: "print", Args: []interface{}{"hello", "Linda"}},
	}
	if err := linda.Enqueue(context.Background(), b, s, job, 0); err != nil {
		return err
	}
	if err := linda.Init(linda.Config{
		Queue: "examples", Timeout: 60, Interval: 250 * time.Millisecond,
		PollerNum: 1, WorkerNum: 4,
	}, b, s); err != nil {
		return err
	}
	defer linda.Close()
	return linda.Run()
}
```

`Enqueue` takes a delay in **seconds**; zero publishes immediately. `Run` blocks
until `Quit` requests a stop, then drains active attempts and closes the driver
views. Completed records remain in the saver. For a service that stops on process
signals, see [running a consumer](docs/runtime.md#running-a-consumer).

### PostgreSQL

![Linda processing one PostgreSQL job](examples/videos/postgres.gif)

Open one shared store to make publishing and completion transactional. The following
function assumes the schema has already been initialized with `store.Migrate(ctx)`;
connection constructors never create tables:

```go
func publish(ctx context.Context, rawURL string, job *linda.Job) error {
	store, err := linda.NewPostgres(ctx, rawURL)
	if err != nil {
		return err
	}
	defer store.Close()
	b, s := store.Broker(), store.Saver()
	defer b.Close()
	defer s.Close()
	return linda.Enqueue(ctx, b, s, job, 0)
}
```

For a consumer, pass views from that same store to `Init`, and close the store
after `Run` returns. Independent factory calls create separate pools, even when
their URLs are identical.

From a repository checkout, run the PostgreSQL example against an existing local
database. `examples/postgres` and `example/postgres` are the same flow:

```sh
LINDA_POSTGRES_URL='postgres://linda:password@localhost:5432/jobs?sslmode=disable&timeout=5000' \
  go run ./examples/postgres -migrate
```

It explicitly creates Linda's tables, prints `hello PostgreSQL` and exits. Omit
`-migrate` once the tables exist. See the [PostgreSQL guide](docs/postgresql.md) for
schema selection, migrations, leases and recovery. The connection string above
uses local development TLS settings. Redis quick start, delayed delivery and
retry programs live under [`examples/`](examples/README.md).

## Choose a backend

| Broker and saver arrangement | Acknowledgment protection | Saved state and queue changes |
| --- | --- | --- |
| Redis / Redis | Job ID | Separate operations |
| PostgreSQL views from one store | Live lease token | One transaction |
| Independent PostgreSQL drivers | Live lease token | Separate operations |
| Redis / PostgreSQL mixed pair | Determined by the broker | Separate operations |

With independent backends, `Enqueue` saves before publishing; workers save results
before acknowledging or rescheduling. A publish failure can leave a saved job
without a queue entry. Shared PostgreSQL operations commit both changes together
and reject stale completion attempts. See [delivery and recovery](docs/runtime.md#delivery-and-recovery)
for failure boundaries and retry guidance.

Redis broker queue names must not end in `:reserved` or `:delayed`. `Init` and
`Enqueue` reject these names before taking ownership or writing job data. See
[Redis queue naming](docs/redis.md#queue-and-persistence-model).

## Job behavior

| Setting | Behavior |
| --- | --- |
| `Period == 0` | One-shot execution; a successful attempt is acknowledged. |
| `Period > 0` | Schedule another attempt after `Period` seconds, including after a handler failure. |
| `Retry` | Maximum consecutive failed attempts for a one-shot job. `3` permits three failures in total; `0` or `1` stops after the first. |
| `Config.Timeout` | Reservation lifetime in seconds; it does not interrupt a handler. |
| URL `timeout` | Connection/storage timeout in milliseconds; default `1000`. |

One-shot failures below the limit retry after **300 seconds**, or after
`Config.RetryDelay` when that value is a positive whole number of seconds.
Handler errors, panics and missing handlers count as failures. Set
`Config.OnExhausted` to observe a one-shot job after its final failure has been
saved and acknowledged. Token leases stay fixed unless `Config.LeaseRenew` is
set on a broker that implements `LeaseRenewer`; PostgreSQL does, and Redis does
not, because Redis acknowledgments are not fenced by a token. Allow time for
dispatch, execution and result persistence when choosing a lease lifetime. See
[runtime configuration and job state](docs/runtime.md) for the full execution
model.

`QueueStats` and `Cancel` inspect or remove waiting work without reserving it.
A live reservation is left for the worker that holds it. Details are in the
[runtime guide](docs/runtime.md#queue-inspection-and-cancellation).

![A Redis job failing once, then succeeding](examples/videos/retry.gif)

## Documentation

| Guide | Contents |
| --- | --- |
| [Runtime and job lifecycle](docs/runtime.md) | Consumer setup, scheduling, configuration, shutdown and recovery. |
| [Redis](docs/redis.md) | Connection URLs, TLS/authentication, key formats and compatibility. |
| [PostgreSQL](docs/postgresql.md) | Shared stores, explicit migrations, transactions, leases and operations. |
| [Architecture and driver extension](docs/architecture.md) | Package layout, optional capabilities and resource ownership. |
| [Development and testing](docs/testing.md) | Unit/integration tests, CI checks and benchmarks. |
| [API reference](https://pkg.go.dev/github.com/amlun/linda) | Exported types, functions and methods. |

The original `Broker` and `Saver` interfaces, Redis type names, keys and Lua
constants remain available. Independent driver packages live under `backend/`;
root aliases preserve existing source compatibility. See the
[compatibility notes](docs/architecture.md#compatibility) when extending or wrapping
a driver.

## Development

```sh
git clone https://github.com/amlun/linda.git
cd linda
go mod download
go test ./...
go test -mod=readonly -race -shuffle=on -timeout=120s ./...
go vet ./...
go build ./...
```

Real-service tests and benchmarks are documented in the [testing guide](docs/testing.md).
The [CI workflow](.github/workflows/go.yml) also checks module consistency and
formatting.

## License

Linda is available under the [MIT License](LICENSE).

Inspired by [beanstalkd](https://github.com/kr/beanstalkd) and
[goworker](https://github.com/benmanns/goworker). Built with
[Redigo](https://github.com/gomodule/redigo), [pgx](https://github.com/jackc/pgx)
and [Logrus](https://github.com/sirupsen/logrus).
