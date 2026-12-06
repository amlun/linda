# Linda

[![Go](https://github.com/amlun/linda/actions/workflows/go.yml/badge.svg)](https://github.com/amlun/linda/actions/workflows/go.yml)
[![Go Reference](https://pkg.go.dev/badge/github.com/amlun/linda.svg)](https://pkg.go.dev/github.com/amlun/linda)
[![GoReport](https://goreportcard.com/badge/github.com/amlun/linda)](https://goreportcard.com/report/github.com/amlun/linda)

Linda polls background jobs from a broker and dispatches them to concurrent workers.
The broker manages ready, reserved and delayed job IDs; the saver stores payloads and
execution state. Redis and Redis over TLS are supported out of the box.

## Installation

Use Go **1.27 or newer**; the recommended toolchain is **Go 1.27.4**.
Dependencies are managed with Go Modules.

```sh
go get github.com/amlun/linda
```

For development:

```sh
git clone https://github.com/amlun/linda.git
cd linda
go mod download
go test ./...
```

## Getting started

Start Redis locally, then publish a job:

```go
b, err := linda.NewBroker("redis://localhost:6379/0?timeout=1000")
if err != nil {
    return err
}
defer b.Close()
s, err := linda.NewSaver("redis://localhost:6379/0?timeout=1000")
if err != nil {
    return err
}
defer s.Close()

job := &linda.Job{
    ID: "example-1", Queue: "test", Retry: 3, CreatedAt: time.Now(),
    Payload: linda.Payload{Class: "printArgs", Args: []interface{}{"hello"}},
}
if err := s.Put(job); err != nil {
    return err
}
return b.Push(job.Queue, job.ID)
```

Register the handler and run a consumer:

```go
linda.RegisterWorkers("printArgs", func(args ...interface{}) error {
    fmt.Println(args...)
    return nil
})
if err := linda.Init(linda.Config{
    Queue: "test", Timeout: 60, Interval: time.Second,
    PollerNum: 1, WorkerNum: 4,
}, b, s); err != nil {
    return err
}
// Call linda.Quit() from a signal handler or another goroutine to stop.
return linda.Run()
```

Complete runnable examples handle connection errors, signals and resource cleanup:

```sh
go run ./example/push_jobs
go run ./example/print_args
```

Each `NewBroker` and `NewSaver` call creates its own Redis connection pool. URLs
support Redis authentication and database selection, for example
`rediss://user:password@redis.example.com:6379/1?timeout=2000`. The optional `timeout`
is a positive integer in milliseconds (default 1000), applied to connecting,
reading and writing. Constructors report connection and authentication failures.
When upgrading an application that checks for missing saved jobs, import
`github.com/gomodule/redigo/redis` for `redis.ErrNil`. RedisSaver requires job IDs
and queue names to be valid UTF-8 so JSON persistence preserves their exact values.

## Execution and retries

| Setting | Behavior |
| --- | --- |
| `Period == 0` | A one-shot job is removed from the broker after a successful handler call. |
| `Period > 0` | Schedule the job again after `Period` seconds, including after handler failures. |
| `Retry` | Maximum consecutive failed attempts for a one-shot job, retaining the original failure-limit convention. A value of 3 allows 3 failed attempts in total; 0 or 1 stops after the first failure. |
| `State.Retries` | Consecutive handler failures, including panics and missing registered handlers; reset after success. |
| `State.RunTimes` | Number of successful handler calls. `LastRunAt` records the most recent successful call. |

One-shot failures below the failure limit retry after 300 seconds. Handler errors
and panics are logged; a worker continues processing subsequent jobs. Execution
state is saved **before** the broker acknowledges or reschedules the job. If saving
fails, the reservation remains for recovery after its timeout. Once the failure
limit has been saved, redelivery of a failed one-shot job only retries acknowledgment;
it does not run the handler again. Completed job records remain in the saver and can
be removed explicitly with `Saver.Delete`.

Jobs are delivered **at least once**. Handlers should be idempotent, and reservation
`Timeout` should exceed the maximum expected handler duration. Reservations are not
renewed while a handler runs. A process crash between a side effect and its saved
state or acknowledgment can cause another execution. Enqueue each job ID once and
avoid reusing a job ID while it is pending or running.

## Configuration and shutdown

`Queue` must be nonblank, and `Timeout` (seconds), `Interval` and `WorkerNum` must be
positive. `PollerNum` defaults to 1 when zero; positive values run that many pollers.
Negative values are rejected. `Interval` is the wait between empty/error polls;
backlogged queues are consumed continuously. Delayed jobs become eligible after
their delay and are picked up on a subsequent poll, so actual timing also includes
polling and worker availability.

`Run` blocks until stopped and rejects another concurrent `Run`. `Quit` is safe to
call repeatedly and requests shutdown without waiting. `Close` requests shutdown,
waits for active pollers and handlers, and closes both drivers. A handler that needs
to stop the service should call `Quit`. Handlers must return for shutdown to finish.
After shutdown, call `Init` with new, open drivers before running again. Calling
`Init` again while already initialized keeps the current configuration.

## Custom drivers

The exported `Broker` and `Saver` interfaces are defined in the package API. Their
implementations must support concurrent use. To create an independent custom driver
for each connection, register a constructor:

```go
linda.RegisterBrokerFactory("custom", func() linda.Broker { return &MyBroker{} })
linda.RegisterSaverFactory("custom", func() linda.Saver { return &MySaver{} })
```

The original `RegisterBroker` and `RegisterSaver` APIs remain available and reuse the
provided instance. `RegisterWorkers` may run concurrently with processing and rejects
nil handlers.

## Tests and benchmarks

Unit tests start isolated, in-process Redis servers with Lua support through
[miniredis](https://github.com/alicebob/miniredis). They require no external Redis
installation and do not use a shared local database.

```sh
go test ./...
go test -race -shuffle=on -coverprofile=coverage.out ./...
go vet ./...
go mod verify
go test -run '^$' -bench . -benchmem ./...
```

An optional integration test uses only unique job/queue keys on a real Redis server:

```sh
LINDA_REDIS_URL=redis://localhost:6379/0 go test -run TestRedisIntegration -v
```

CI runs the tests and race detector with Redis 7 and 8 service containers.

Redis Lua scripts are cached with `EVALSHA` and transparently reloaded after a script
cache flush. Expired jobs move in batches of up to 100 per source queue per poll;
large backlogs drain over multiple polls to bound each Redis script's work.
Connection pools check idle connections rather than sending `PING` on every borrow.
Benchmark timings against miniredis include its Lua interpreter and are useful as
regression checks; measure production throughput against your Redis deployment.

## Design

![System design](images/linda.png)

```text
                        delay expires
    Later -> DELAYED -------------------> READY
                ^                           |
                | Release                   | Reserve
                |                           v
                +---------------------- RESERVED -- Delete -> complete
                                            |
                                            +-- timeout --> READY
```

Inspired by [beanstalkd](https://github.com/kr/beanstalkd) and
[goworker](https://github.com/benmanns/goworker). Built with
[redigo](https://github.com/gomodule/redigo) and
[logrus](https://github.com/sirupsen/logrus).
