package linda

import (
	"context"
	"sync"
	"time"

	"github.com/sirupsen/logrus"
)

type worker struct {
	process
	broker Broker
	saver  Saver
	queue  string
	lease  LeaseBroker
	atomic AtomicBackend
}

type workerFunc func(...interface{}) error

func newWorker(id string, b Broker, s Saver, queue string) (*worker, error) {
	process, err := newProcess("worker-" + id)
	if err != nil {
		return nil, err
	}
	w := &worker{process: *process, broker: b, saver: s, queue: queue}
	if lease, ok := b.(LeaseBroker); ok {
		w.lease = lease
		w.atomic = atomicBackendFor(b, s)
	}
	return w, nil
}

// work keeps the original ID channel entry point as a thin compatibility wrapper.
func (w *worker) work(jobIDs <-chan string, monitor *sync.WaitGroup) {
	w.startWorking(func() (Reservation, bool) {
		id, ok := <-jobIDs
		return Reservation{ID: id, Queue: w.queue}, ok
	}, monitor)
}

func (w *worker) workReservations(jobs <-chan Reservation, monitor *sync.WaitGroup) {
	w.startWorking(func() (Reservation, bool) {
		reservation, ok := <-jobs
		return reservation, ok
	}, monitor)
}

func (w *worker) startWorking(next func() (Reservation, bool), monitor *sync.WaitGroup) {
	monitor.Add(1)
	go func() {
		defer monitor.Done()
		logrus.Debugf("worker {%s} start...", w)
		defer logrus.Debugf("worker {%s} stop...", w)
		for {
			reservation, ok := next()
			if !ok {
				return
			}
			w.processReservation(reservation)
		}
	}()
}

func (w *worker) processReservation(reservation Reservation) {
	if reservation.ID == "" || reservation.Queue != w.queue || (w.lease != nil && reservation.Token == "") {
		logrus.Errorf("worker rejected invalid reservation for job %q in queue %q", reservation.ID, reservation.Queue)
		return
	}
	// Polling is cancelled by Quit, but active reads, handlers and result writes
	// drain gracefully. Each driver is responsible for bounding its operations.
	// Keep legacy Get/Put dispatch: existing savers may embed a built-in driver
	// and override these methods. Preferring newly promoted context methods
	// would silently bypass those overrides. Built-in Get/Put methods already
	// delegate to their context implementations with a background context.
	ctx := context.Background()
	job, err := w.saver.Get(reservation.ID)
	if err != nil || job == nil {
		logrus.Errorf("saver.Get(%q) returned job %v, error: %v", reservation.ID, job, err)
		return
	}
	if job.ID != reservation.ID || job.Queue != w.queue {
		logrus.Errorf("reserved job %q from queue %q does not match saved job %q from queue %q", reservation.ID, w.queue, job.ID, job.Queue)
		return
	}
	// A previous attempt may have saved its final failure but failed to
	// acknowledge it. Redelivery must only retry that acknowledgment.
	if job.Period == 0 && job.State.Retries > 0 && job.State.Retries >= job.Retry {
		if err := w.transition(ctx, reservation, Completion{}); err != nil {
			logrus.Errorf("acknowledge exhausted job %q error: %v", reservation.ID, err)
		}
		return
	}
	// A saver may return an in-memory object. Do not change its stored state
	// before persistence succeeds.
	copy := *job
	job = &copy
	w.run(job, lookupWorker(job.Payload.Class))
	completion := jobCompletion(job)
	if w.atomic != nil {
		if err := w.atomic.Finish(ctx, reservation, job, completion); err != nil {
			logrus.Errorf("finish job %q error: %v", reservation.ID, err)
		}
		// A transaction failure, including a lost lease, must never fall back
		// to separately saving state or acknowledging by ID.
		return
	}
	if err := w.saver.Put(job); err != nil {
		logrus.Errorf("saver.Put(%q) error: %v", reservation.ID, err)
		// Keep the reservation so it can be recovered after its timeout.
		return
	}
	// Mixed backends cannot make the saver write and lease transition atomic;
	// a lease check protects acknowledgment, but cannot fence the saver write.
	if err := w.transition(ctx, reservation, completion); err != nil {
		logrus.Errorf("schedule job %q error: %v", reservation.ID, err)
	}
}

func (w *worker) run(job *Job, handler workerFunc) {
	defer func() {
		if r := recover(); r != nil {
			logrus.Errorf("workerFunc(%s) panic: %v", job, r)
			job.State.Retries++
		}
	}()
	logrus.Debugf("run job {%s}", job)
	if handler == nil {
		logrus.Errorf("no worker for job {%s}", job)
		job.State.Retries++
		return
	}
	if err := handler(job.Payload.Args...); err != nil {
		logrus.Errorf("workerFunc(%s) error: %v", job, err)
		job.State.Retries++
		return
	}
	job.State.RunTimes++
	job.State.LastRunAt = time.Now()
	job.State.Retries = 0
}

func jobCompletion(job *Job) Completion {
	if job.Period > 0 {
		return Completion{Reschedule: true, Delay: job.Period}
	}
	// Retry is the maximum number of consecutive failed attempts. Successful
	// one-shot jobs are always acknowledged, regardless of their retry limit.
	if job.State.Retries == 0 || job.State.Retries >= job.Retry {
		return Completion{}
	}
	return Completion{Reschedule: true, Delay: 300}
}

func (w *worker) nextRun(job *Job) error {
	return w.transition(context.Background(), Reservation{ID: job.ID, Queue: job.Queue}, jobCompletion(job))
}

func (w *worker) transition(ctx context.Context, reservation Reservation, completion Completion) error {
	if w.lease != nil {
		if reservation.Token == "" {
			return ErrLeaseLost
		}
		if completion.Reschedule {
			return w.lease.ReleaseLease(ctx, reservation, completion.Delay)
		}
		return w.lease.AckLease(ctx, reservation)
	}
	if completion.Reschedule {
		return w.broker.Release(reservation.Queue, reservation.ID, completion.Delay)
	}
	return w.broker.Delete(reservation.Queue, reservation.ID)
}
