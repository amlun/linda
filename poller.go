package linda

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
)

type poller struct {
	process
	broker Broker
	lease  LeaseBroker
	ready  ReserveReadyBroker
	quit   <-chan struct{}
}

func newPoller(b Broker, quit <-chan struct{}) (*poller, error) {
	process, err := newProcess("poller")
	if err != nil {
		return nil, err
	}
	lease, _ := b.(LeaseBroker)
	p := &poller{process: *process, broker: b, lease: lease, quit: quit}
	// Lease brokers claim expired work directly. ReserveReady replaces the
	// separate migration and reserve round trips for everyone else.
	if lease == nil {
		p.ready, _ = b.(ReserveReadyBroker)
	}
	return p, nil
}

// poll preserves the original internal entry point for legacy callers. Both
// entry points use the same polling loop; production retains full reservations.
func (p *poller) poll(jobIDs chan<- string, queue string, timeout int64, interval time.Duration, monitor *sync.WaitGroup) {
	p.startPolling(queue, timeout, interval, monitor, func(ctx context.Context, reservation Reservation) bool {
		select {
		case jobIDs <- reservation.ID:
			return true
		case <-p.quit:
		case <-ctx.Done():
		}
		return false
	})
}

func (p *poller) pollReservations(jobs chan<- Reservation, queue string, timeout int64, interval time.Duration, monitor *sync.WaitGroup) {
	p.startPolling(queue, timeout, interval, monitor, func(ctx context.Context, reservation Reservation) bool {
		select {
		case jobs <- reservation:
			return true
		case <-p.quit:
		case <-ctx.Done():
		}
		return false
	})
}

func (p *poller) startPolling(queue string, timeout int64, interval time.Duration, monitor *sync.WaitGroup, deliver func(context.Context, Reservation) bool) {
	monitor.Add(1)
	go func() {
		defer monitor.Done()
		logrus.Debugf("poller {%s} start...", p)
		defer logrus.Debugf("poller {%s} stop...", p)
		ctx, cancel := context.WithCancel(context.Background())
		watcherDone := make(chan struct{})
		go func() {
			defer close(watcherDone)
			select {
			case <-p.quit:
				cancel()
			case <-ctx.Done():
			}
		}()
		defer func() { cancel(); <-watcherDone }()

		for {
			if p.stopped(ctx) {
				return
			}
			// Lease-aware drivers select eligible records directly. ReserveReady
			// migrates inside the reserve call. Other brokers keep the legacy
			// migration hook immediately before Reserve.
			if p.lease == nil && p.ready == nil {
				p.broker.MigrateExpiredJobs(queue)
				if p.stopped(ctx) {
					return
				}
			}
			reservation, err := p.reserve(ctx, queue, timeout)
			if p.stopped(ctx) {
				// Leave an undelivered reservation for timeout recovery.
				return
			}
			if err != nil {
				logrus.Errorf("broker reserve(%q) error: %v", queue, err)
			} else if reservation.ID != "" {
				if !deliver(ctx, reservation) {
					return
				}
				continue
			}

			timer := time.NewTimer(interval)
			select {
			case <-p.quit:
				timer.Stop()
				return
			case <-ctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()
}

func (p *poller) reserve(ctx context.Context, queue string, timeout int64) (Reservation, error) {
	if p.lease != nil {
		reservation, err := p.lease.ReserveLease(ctx, queue, timeout)
		if err != nil {
			return Reservation{}, err
		}
		if reservation.ID != "" && (reservation.Queue != queue || reservation.Token == "") {
			return Reservation{}, errors.New("broker returned a reservation with an invalid queue or empty lease token")
		}
		return reservation, nil
	}
	if p.ready != nil {
		id, err := p.ready.ReserveReady(queue, timeout)
		return Reservation{ID: id, Queue: queue}, err
	}
	id, err := p.broker.Reserve(queue, timeout)
	return Reservation{ID: id, Queue: queue}, err
}

func (p *poller) stopped(ctx context.Context) bool {
	select {
	case <-p.quit:
		return true
	case <-ctx.Done():
		return true
	default:
		return false
	}
}
