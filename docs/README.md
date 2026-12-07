# Documentation

Linda is a Go library for background job processing with Redis and PostgreSQL.
Start with the [project overview and quick start](../README.md), then use the
guides below for application setup, delivery guarantees and driver development.

| Guide | Use it to |
| --- | --- |
| [Runtime and job lifecycle](runtime.md) | Publish jobs, configure workers, handle shutdown and plan failure recovery. |
| [Redis](redis.md) | Configure connections and understand queue keys, context methods and legacy compatibility. |
| [PostgreSQL](postgresql.md) | Initialize schemas and use shared transactions, lease tokens and connection pools. |
| [Architecture and driver extension](architecture.md) | Understand package boundaries and implement optional backend capabilities. |
| [Development and testing](testing.md) | Run unit tests, real-service regressions, CI checks and benchmarks. |
| [API reference](https://pkg.go.dev/github.com/amlun/linda) | Look up exported types, functions and method signatures. |

## Examples

Run the examples from a repository checkout. They require their corresponding
server and report connection failures.

| Example | Behavior |
| --- | --- |
| [Redis quick start](../examples/redis/main.go) | Publishes one job with `Enqueue`, prints it and exits. |
| [Delayed job](../examples/delayed/main.go) | Publishes a job with a two-second delay and exits after printing it. |
| [Retry](../examples/retry/main.go) | Fails once, retries after `RetryDelay` of one second, then exits. |
| [PostgreSQL](../examples/postgres/main.go) | Uses one `NewPostgres` store so enqueue and completion commit the saved job and the queue ID together. [`example/postgres`](../example/postgres/main.go) is the same transactional flow. |
| [Mixed pair](../examples/mixed/main.go) | Redis broker and PostgreSQL saver from `NewBroker` and `NewSaver`. The two writes stay independent. |
| [Redis publisher](../example/push_jobs/main.go) | Publishes one periodic job to local Redis using the original save/push API. |
| [Redis consumer](../example/print_args/main.go) | Consumes the publisher's queue until a shutdown signal. |

The README also includes a complete Redis program using `Enqueue`; the
[runtime guide](runtime.md#running-a-consumer) includes a complete consumer with
signal handling.

## Time units and ownership

`Enqueue` delays, `Job.Period` and reservation `Config.Timeout` values are in
**seconds**. The URL `timeout` value is in **milliseconds**, while `Config.Interval`
is a Go `time.Duration`.

`Run` drains active attempts and closes the supplied broker and saver views.
A shared PostgreSQL `Store` remains caller-owned and must be closed after
`Run` returns. See [shutdown and runtime ownership](runtime.md#shutdown-and-runtime-ownership)
for the complete lifecycle.
