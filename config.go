package linda

import (
	"errors"
	"strings"
	"time"
)

// Config controls a runtime's polling and worker concurrency. Timeouts are in
// seconds; Interval is the pause after an empty or unsuccessful reservation.
type Config struct {
	Queue     string
	Timeout   int64
	Interval  time.Duration
	PollerNum int
	WorkerNum int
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
	return c, nil
}
