package linda

import (
	"sync"
	"time"

	"github.com/sirupsen/logrus"
)

type worker struct {
	process
	broker Broker
	saver  Saver
	queue  string
}

type workerFunc func(...interface{}) error

func newWorker(id string, b Broker, s Saver, queue string) (*worker, error) {
	process, err := newProcess("worker-" + id)
	if err != nil {
		return nil, err
	}
	return &worker{process: *process, broker: b, saver: s, queue: queue}, nil
}

func (w *worker) work(jobIDs <-chan string, monitor *sync.WaitGroup) {
	monitor.Add(1)
	go func() {
		defer monitor.Done()
		logrus.Debugf("worker {%s} start...", w)
		defer logrus.Debugf("worker {%s} stop...", w)
		for jobID := range jobIDs {
			job, err := w.saver.Get(jobID)
			if err != nil || job == nil {
				logrus.Errorf("saver.Get(%q) returned job %v, error: %v", jobID, job, err)
				continue
			}
			if job.ID != jobID || job.Queue != w.queue {
				logrus.Errorf("reserved job %q from queue %q does not match saved job %q from queue %q", jobID, w.queue, job.ID, job.Queue)
				continue
			}
			// A previous attempt may have saved its final failure but failed to
			// acknowledge it. Redelivery must only retry that acknowledgment.
			if job.Period == 0 && job.State.Retries > 0 && job.State.Retries >= job.Retry {
				if err := w.broker.Delete(job.Queue, job.ID); err != nil {
					logrus.Errorf("acknowledge exhausted job %q error: %v", jobID, err)
				}
				continue
			}
			// A saver may return an in-memory object. Do not change its stored
			// state before Put succeeds.
			copy := *job
			job = &copy
			w.run(job, lookupWorker(job.Payload.Class))
			if err := w.saver.Put(job); err != nil {
				logrus.Errorf("saver.Put(%q) error: %v", jobID, err)
				// Keep the reservation so it can be recovered after its timeout.
				continue
			}
			if err := w.nextRun(job); err != nil {
				logrus.Errorf("schedule job %q error: %v", jobID, err)
			}
		}
	}()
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

func (w *worker) nextRun(job *Job) error {
	if job.Period != 0 {
		return w.broker.Release(job.Queue, job.ID, job.Period)
	}
	// Retry is the maximum number of consecutive failed attempts. Successful
	// one-shot jobs are always acknowledged, regardless of their retry limit.
	if job.State.Retries == 0 || job.State.Retries >= job.Retry {
		return w.broker.Delete(job.Queue, job.ID)
	}
	return w.broker.Release(job.Queue, job.ID, 300)
}
