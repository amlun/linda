package linda

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"
	"unicode/utf8"
)

// Enqueue saves a job and publishes it after delay seconds. Drivers sharing an
// AtomicBackend perform both operations in one transaction. Other pairs save
// before publishing; a publishing failure leaves the saved job available for
// inspection or retry and never deletes a possibly preexisting record. Job IDs
// and queue names must be valid UTF-8 without NUL; delay and period seconds must
// fit a time.Duration so the helper can safely serve mixed backends. A broker's
// optional QueueValidator is checked before any job data is written.
//
// Context-aware operations are preferred. Cancellation cannot interrupt a legacy
// driver call, but prevents subsequent operations once that call returns.
func Enqueue(ctx context.Context, broker Broker, saver Saver, job *Job, delay int64) error {
	if ctx == nil {
		return errors.New("linda enqueue context must not be nil")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if isNilDriver(broker) || isNilDriver(saver) {
		return errors.New("linda enqueue broker and saver must not be nil")
	}
	if job == nil {
		return errors.New("linda enqueue job must not be nil")
	}
	if job.ID == "" || strings.TrimSpace(job.Queue) == "" {
		return errors.New("linda enqueue job ID and queue must not be empty")
	}
	if !utf8.ValidString(job.ID) || !utf8.ValidString(job.Queue) {
		return errors.New("linda enqueue job ID and queue must be valid UTF-8")
	}
	if strings.ContainsRune(job.ID, 0) || strings.ContainsRune(job.Queue, 0) {
		return errors.New("linda enqueue job ID and queue must not contain NUL")
	}
	if job.Period < 0 || job.Retry < 0 {
		return errors.New("linda enqueue job period and retry must be nonnegative")
	}
	// Bound seconds before any driver can multiply them into a duration. This
	// also keeps mixed backends from saving a job the queue cannot schedule.
	const maxSeconds = int64(math.MaxInt64) / int64(time.Second)
	if job.Period > maxSeconds {
		return errors.New("linda enqueue job period must fit a time.Duration")
	}
	if delay < 0 || delay > maxSeconds || delay > math.MaxInt64-time.Now().Unix() {
		return errors.New("linda enqueue delay must be nonnegative and fit a time.Duration and UNIX timestamp")
	}
	if err := validateBrokerQueue(broker, job.Queue); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if atomic := atomicBackendFor(broker, saver); atomic != nil {
		return atomic.Enqueue(ctx, job, delay)
	}

	if contextual, ok := saver.(ContextSaver); ok {
		if err := contextual.PutContext(ctx, job); err != nil {
			return err
		}
	} else if err := saver.Put(job); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if contextual, ok := broker.(ContextBroker); ok {
		if delay == 0 {
			return contextual.PushContext(ctx, job.Queue, job.ID)
		}
		return contextual.LaterContext(ctx, job.Queue, job.ID, delay)
	}
	if delay == 0 {
		return broker.Push(job.Queue, job.ID)
	}
	return broker.Later(job.Queue, job.ID, delay)
}

func atomicBackendFor(broker Broker, saver Saver) AtomicBackend {
	// Promoted AtomicWith on a wrapper that embeds *PostgresBroker must not
	// replace the wrapper's own persistence methods.
	if embedsBuiltinBroker(broker) {
		return nil
	}
	if atomic, ok := broker.(AtomicBroker); ok {
		coordinator := atomic.AtomicWith(saver)
		if !isNilDriver(coordinator) {
			return coordinator
		}
	}
	return nil
}
