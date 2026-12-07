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
// # Connections
//
// NewBroker and NewSaver accept redis, rediss, postgres, and postgresql URLs.
// Each call opens its own pool, so identical URLs and mixed Redis/PostgreSQL
// pairs are independent: Enqueue saves before publishing, and workers save
// before acknowledging or rescheduling. A publish failure can leave a saved job
// with no queue entry. Acknowledgment protection follows the broker. Redis
// deletes by job ID; PostgreSQL checks a live lease token.
//
// NewPostgres opens one caller-owned store. Use it only when both sides are
// PostgreSQL and the saved job and queue ID should commit together. Call Migrate
// explicitly, pass store.Broker and store.Saver to Enqueue and Init, and close
// the store after Run returns. Closing a view does not close the store. That
// transaction covers Linda's tables only. It does not join an application SQL
// transaction or handler side effects such as HTTP, email, or other tables.
// Handlers stay idempotent with or without the shared store. Constructors never
// create tables.
//
// Init binds that broker and saver until the runtime stops. A later Init does
// not replace them. ReserveReady is selected only for a concrete Redis broker.
// Lease renewal and AtomicWith are selected for a concrete PostgreSQL broker,
// or for a type that declares those methods itself, not for a wrapper that only
// embeds a built-in driver.
//
// # Scheduling and delivery
//
// A successful one-shot job (Period == 0) is removed from the broker. Failed
// one-shot jobs retry after Config.RetryDelay, or after 300 seconds when that
// delay is zero, while their consecutive failure count is below Retry. A Retry
// of 3 permits three failed attempts in total; 0 or 1 stops after the first
// failure. Periodic jobs are scheduled again after Period seconds, including
// after a handler error. Completed records remain in the saver until explicitly
// deleted.
//
// Delivery is at least once: a reservation can expire while a handler is still
// running, and a process can stop between executing a side effect and acknowledging
// the job. Config.LeaseRenew can extend a concrete PostgreSQL lease, or a lease
// from a broker that implements LeaseRenewer itself, for the whole hold. Renewal
// does not interrupt the handler. Otherwise the lease stays fixed. Set
// Config.Timeout above dispatch, execution and persistence time, and make handlers
// idempotent. Broker and Saver implementations must support concurrent use.
package linda
