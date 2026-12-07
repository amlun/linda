// Package linda runs background jobs using pluggable queue and storage drivers.
//
// # Publishing and processing
//
// Redis and PostgreSQL drivers are included. Register a Go handler for a job's
// Payload.Class with RegisterWorkers, publish with Enqueue, then call Init and
// Run to consume its queue. Enqueue delays, Job.Period and Config.Timeout are in
// seconds; URL timeout values are in milliseconds. Config.Interval is a
// time.Duration.
//
// Run blocks until Quit requests a stop, then drains active attempts before
// closing both driver views. Quit is safe to call inside a handler. Close waits
// for shutdown and should be called outside handlers. A runtime consumes one
// queue, and only one runtime can be initialized per process.
//
// # PostgreSQL transactions
//
// NewPostgres opens a caller-owned shared store. Call its Migrate method explicitly
// during installation or deployment, obtain its Broker and Saver views, and close
// the store after Run returns. The shared store atomically saves/publishes jobs
// and saves/acknowledges or reschedules their execution state. Lease tokens reject
// stale completions. Independent drivers use separate save and queue operations.
// These transactions cover Linda's own data and do not join application SQL
// transactions or encompass external handler side effects.
//
// # Scheduling and delivery
//
// A successful one-shot job (Period == 0) is removed from the broker. Failed
// one-shot jobs retry after 300 seconds while their consecutive failure count is
// below Retry. A Retry of 3 permits three failed attempts in total; 0 or 1 stops
// after the first failure. Periodic jobs are scheduled again after Period seconds,
// including after a handler error. Completed records remain in the saver until
// explicitly deleted.
//
// Delivery is at least once: a reservation can expire while a handler is still
// running, and a process can stop between executing a side effect and acknowledging
// the job. Reservations are not renewed and do not interrupt handlers. Set
// Config.Timeout above dispatch, execution and persistence time, and make handlers
// idempotent. Broker and Saver implementations must support concurrent use.
package linda
