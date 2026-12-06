// Package linda runs background jobs using pluggable queue and storage drivers.
//
// Redis brokers maintain ready lists and reserved/delayed sorted sets. Save a Job
// with Saver.Put before enqueuing its ID with Broker.Push or Broker.Later, register
// its Payload.Class with RegisterWorkers, then call Init and Run. Run blocks until
// Quit is called and waits for active handlers before closing both drivers.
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
