package linda

import (
	"sync"
	"time"

	"github.com/sirupsen/logrus"
)

type poller struct {
	process
	broker Broker
	quit   <-chan struct{}
}

func newPoller(b Broker, quit <-chan struct{}) (*poller, error) {
	process, err := newProcess("poller")
	if err != nil {
		return nil, err
	}
	return &poller{process: *process, broker: b, quit: quit}, nil
}

func (p *poller) poll(jobIDs chan<- string, queue string, timeout int64, interval time.Duration, monitor *sync.WaitGroup) {
	monitor.Add(1)
	go func() {
		defer monitor.Done()
		logrus.Debugf("poller {%s} start...", p)
		defer logrus.Debugf("poller {%s} stop...", p)
		for {
			select {
			case <-p.quit:
				return
			default:
			}
			p.broker.MigrateExpiredJobs(queue)
			select {
			case <-p.quit:
				return
			default:
			}
			jobID, err := p.broker.Reserve(queue, timeout)
			if err != nil {
				logrus.Errorf("broker.Reserve(%q) error: %v", queue, err)
			} else if jobID != "" {
				select {
				case jobIDs <- jobID:
				case <-p.quit:
					// Leave this reservation untouched for timeout recovery.
					return
				}
				continue
			}

			timer := time.NewTimer(interval)
			select {
			case <-p.quit:
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
}
