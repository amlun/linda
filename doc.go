// Package linda runs background jobs using pluggable queue and storage drivers.
//
// Redis and PostgreSQL drivers are included. Publish a job with Enqueue, register
// its Payload.Class with RegisterWorkers, then call Init and Run. Run blocks until
// Quit is called and waits for active handlers before closing both driver views.
// NewPostgres opens a caller-owned shared store: call Migrate explicitly, obtain
// its Broker and Saver views, and close the store after Run returns. The shared
// store atomically enqueues and saves/acknowledges jobs; independent drivers retain
// separate save and queue operations.
//
// A successful one-shot job (Period == 0) is removed from the broker. Failed
// one-shot jobs retry after 300 seconds until the consecutive failure count reaches
// Retry. Periodic jobs are scheduled again after Period seconds, including after a
// handler error. Execution state is saved before acknowledging or releasing a job;
// completed records remain available in the saver until explicitly deleted.
//
// Delivery is at least once: a reservation can expire while a handler is still
// running, and a process can stop between executing a side effect and acknowledging
// the job. Set Config.Timeout above the expected handler duration and make handlers
// idempotent. Broker and Saver implementations must support concurrent use.
package linda
