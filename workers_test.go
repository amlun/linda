package linda

import (
	"sync"
	"testing"
)

func TestRegisterWorkersRejectsNil(t *testing.T) {
	class := t.Name()
	RegisterWorkers(class, func(...interface{}) error { return nil })
	defer func() {
		if recover() == nil {
			t.Error("RegisterWorkers accepted a nil handler")
		}
		if lookupWorker(class) == nil {
			t.Error("rejected registration replaced existing handler")
		}
	}()
	RegisterWorkers(class, nil)
}

func TestRegisterWorkersCanReplaceHandler(t *testing.T) {
	class := t.Name()
	var got int
	RegisterWorkers(class, func(...interface{}) error { got = 1; return nil })
	RegisterWorkers(class, func(...interface{}) error { got = 2; return nil })
	if err := lookupWorker(class)(); err != nil || got != 2 {
		t.Fatalf("replacement handler result: got=%d err=%v", got, err)
	}
}

func TestRegisterWorkersConcurrentLookupAndReplacement(t *testing.T) {
	class := t.Name()
	handler := workerFunc(func(...interface{}) error { return nil })
	RegisterWorkers(class, handler)
	var monitor sync.WaitGroup
	for i := 0; i < 16; i++ {
		monitor.Add(2)
		go func() {
			defer monitor.Done()
			for j := 0; j < 100; j++ {
				RegisterWorkers(class, handler)
			}
		}()
		go func() {
			defer monitor.Done()
			for j := 0; j < 100; j++ {
				if got := lookupWorker(class); got == nil || got() != nil {
					t.Error("concurrent lookup lost registered handler")
					return
				}
			}
		}()
	}
	monitor.Wait()
}
