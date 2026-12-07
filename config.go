package linda

import (
	"errors"
	"math"
	"strings"
	"time"
)

// Config controls a runtime's polling and worker concurrency. Timeouts are in
// seconds; Interval is the pause after an empty or unsuccessful reservation.
//
// RetryDelay is the wait before a failed one-shot job is retried. Zero keeps
// the historical default of 300 seconds. It must be a whole number of seconds.
// OnExhausted, when set, runs after a one-shot job has reached its retry limit
// and that terminal attempt has been persisted and acknowledged. It may run
// concurrently on worker goroutines and must return quickly; Linda does not
// retry the acknowledgment if the callback fails or panics.
//
// LeaseRenew, when positive, extends token leases while a worker holds a
// reservation. The interval must be shorter than Timeout. Each renewal asks
// the broker for a fresh lease of Timeout seconds and keeps the same token.
// Zero disables renewal. Init enables it for a concrete PostgreSQL broker and
// for a broker that implements LeaseRenewer itself. A wrapper that only embeds
// a built-in broker does not inherit renewal, and Init rejects the interval.
type Config struct {
	Queue       string
	Timeout     int64
	Interval    time.Duration
	PollerNum   int
	WorkerNum   int
	RetryDelay  time.Duration
	OnExhausted func(*Job)
	LeaseRenew  time.Duration

	retryDelaySeconds int64
}

func (c Config) normalized() (Config, error) {
	if strings.TrimSpace(c.Queue) == "" {
		return c, errors.New("linda queue must not be empty")
	}
	if c.Timeout <= 0 {
		return c, errors.New("linda timeout must be positive")
	}
	if c.Interval <= 0 {
		return c, errors.New("linda interval must be positive")
	}
	if c.WorkerNum <= 0 {
		return c, errors.New("linda worker count must be positive")
	}
	if c.PollerNum < 0 {
		return c, errors.New("linda poller count must not be negative")
	}
	if c.PollerNum == 0 {
		c.PollerNum = 1
	}
	if c.RetryDelay < 0 || c.RetryDelay%time.Second != 0 {
		return c, errors.New("linda retry delay must be a nonnegative whole number of seconds")
	}
	c.retryDelaySeconds = int64(c.RetryDelay / time.Second)
	if c.LeaseRenew < 0 {
		return c, errors.New("linda lease renewal interval must not be negative")
	}
	if c.LeaseRenew > 0 {
		const maxSeconds = int64(math.MaxInt64) / int64(time.Second)
		if c.Timeout > maxSeconds {
			return c, errors.New("linda timeout must fit a time.Duration when lease renewal is enabled")
		}
		if c.LeaseRenew >= time.Duration(c.Timeout)*time.Second {
			return c, errors.New("linda lease renewal interval must be shorter than the reservation timeout")
		}
	}
	return c, nil
}
