package linda

import "sync"

var (
	workersMutex sync.RWMutex
	workers      = make(map[string]workerFunc)
)

// RegisterWorkers registers a handler for the Job Payload.Class. A registration
// replaces any previous handler for the class. A nil handler is rejected.
func RegisterWorkers(class string, worker workerFunc) {
	if worker == nil {
		panic("Register worker is nil")
	}
	workersMutex.Lock()
	workers[class] = worker
	workersMutex.Unlock()
}

func lookupWorker(class string) workerFunc {
	workersMutex.RLock()
	worker := workers[class]
	workersMutex.RUnlock()
	return worker
}
