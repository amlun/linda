package linda

import (
	"errors"
	"strconv"
	"sync"

	"github.com/sirupsen/logrus"
)

var (
	initMutex sync.Mutex
	current   *runtime

	ErrNotInitialized = errors.New("you must init linda first")
	ErrAlreadyRunning = errors.New("linda is already running")
)

// runtime owns one initialization's dependencies until all its goroutines stop.
// Its configuration and backends never change after Init publishes it. The
// running and closing flags are protected by initMutex.
type runtime struct {
	config Config
	broker Broker
	saver  Saver

	plan brokerPlan

	quit       chan struct{}
	runDone    chan struct{}
	closed     chan struct{}
	stopOnce   sync.Once
	finishOnce sync.Once
	closeOnce  sync.Once
	running    bool
	closing    bool
}

// Init initializes linda. Repeated calls while initialized leave the active
// configuration and backends unchanged. A call during shutdown waits for it to
// finish before initializing the next runtime.
func Init(c Config, b Broker, s Saver) error {
	c, err := c.normalized()
	if err != nil {
		return err
	}
	if isNilDriver(b) {
		return errors.New("linda broker must not be nil")
	}
	if isNilDriver(s) {
		return errors.New("linda saver must not be nil")
	}
	if err := validateBrokerQueue(b, c.Queue); err != nil {
		return err
	}
	plan := planBroker(b)
	if c.LeaseRenew > 0 && plan.renew == nil {
		return errors.New("linda lease renewal requires a broker that implements LeaseRenewer")
	}

	for {
		initMutex.Lock()
		if current == nil {
			current = &runtime{
				config:  c,
				broker:  b,
				saver:   s,
				plan:    plan,
				quit:    make(chan struct{}),
				runDone: make(chan struct{}),
				closed:  make(chan struct{}),
			}
			initMutex.Unlock()
			return nil
		}
		if !current.closing {
			initMutex.Unlock()
			return nil
		}
		closed := current.closed
		initMutex.Unlock()
		<-closed
	}
}

// Close stops polling, waits for pollers and in-flight workers, and closes the
// backends once. Worker callbacks should call Quit instead of blocking in Close.
func Close() {
	initMutex.Lock()
	r := current
	if r == nil {
		initMutex.Unlock()
		return
	}
	r.closing = true
	r.stop()
	if !r.running {
		r.finishOnce.Do(func() { close(r.runDone) })
	}
	initMutex.Unlock()
	r.close()
}

// Quit requests a graceful stop. It is safe before Init and after shutdown, and
// repeated or concurrent calls have no additional effect.
func Quit() {
	initMutex.Lock()
	if current != nil {
		current.stop()
	}
	initMutex.Unlock()
}

// Run starts the initialized runtime and blocks until it stops. Only one Run
// may be active. A completed Run closes its own backends; call Init to run again.
func Run() error {
	initMutex.Lock()
	r := current
	if r == nil {
		initMutex.Unlock()
		return ErrNotInitialized
	}
	if r.running {
		initMutex.Unlock()
		return ErrAlreadyRunning
	}
	if r.closing {
		initMutex.Unlock()
		return ErrNotInitialized
	}
	r.running = true
	initMutex.Unlock()

	defer func() {
		r.stop()
		initMutex.Lock()
		r.closing = true
		initMutex.Unlock()
		r.finishOnce.Do(func() { close(r.runDone) })
		r.close()
	}()
	return r.run()
}

func (r *runtime) stop() {
	r.stopOnce.Do(func() { close(r.quit) })
}

func (r *runtime) close() {
	<-r.runDone
	r.closeOnce.Do(func() {
		if err := r.broker.Close(); err != nil {
			logrus.Errorf("broker.Close error: %v", err)
		}
		if err := r.saver.Close(); err != nil {
			logrus.Errorf("saver.Close error: %v", err)
		}
		initMutex.Lock()
		if current == r {
			current = nil
		}
		close(r.closed)
		initMutex.Unlock()
	})
}

func (r *runtime) run() error {
	// Construct every process before starting any goroutines so a construction
	// failure cannot leave a poller or worker behind.
	pollers := make([]*poller, r.config.PollerNum)
	for i := range pollers {
		p, err := newPlannedPoller(r.broker, r.plan, r.quit)
		if err != nil {
			return err
		}
		pollers[i] = p
	}
	pool := make([]*worker, r.config.WorkerNum)
	for i := range pool {
		w, err := newPlannedWorker(strconv.Itoa(i), r.broker, r.saver, r.config.Queue, r.plan)
		if err != nil {
			return err
		}
		w.retryDelaySeconds = r.config.retryDelaySeconds
		w.onExhausted = r.config.OnExhausted
		if r.config.LeaseRenew > 0 {
			w.leaseRenew = r.config.LeaseRenew
			w.leaseTimeout = r.config.Timeout
		} else {
			// The plan may name a renewer. Renewal stays off until configured.
			w.renewer = nil
		}
		pool[i] = w
	}

	jobs := make(chan Reservation)
	var pollerMonitor, workerMonitor sync.WaitGroup
	for _, w := range pool {
		w.workReservations(jobs, &workerMonitor)
	}
	for _, p := range pollers {
		p.pollReservations(jobs, r.config.Queue, r.config.Timeout, r.config.Interval, &pollerMonitor)
	}
	pollerMonitor.Wait()
	close(jobs)
	workerMonitor.Wait()
	return nil
}
