// Command retry demonstrates a one-shot job whose first attempt fails and whose
// second attempt completes. RetryDelay is one second here; zero uses Linda's
// 300 second default. The handler records the idempotency key before printing
// the successful result, so a redelivery of the successful attempt does not
// print the payload again. A production handler should store that key in a
// shared system rather than in process memory.
//
//	go run ./examples/retry
//
// Set LINDA_REDIS_URL to override the local Redis default.
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"time"

	"github.com/amlun/linda"
	"github.com/sirupsen/logrus"
)

func main() {
	// Linda logs the handler error as well. This example prints its own
	// retry line, so the library log is set aside to keep the transcript short.
	logrus.SetOutput(io.Discard)
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	rawURL := os.Getenv("LINDA_REDIS_URL")
	if rawURL == "" {
		rawURL = "redis://localhost:6379/0?timeout=1000"
	}
	broker, err := linda.NewBroker(rawURL)
	if err != nil {
		return err
	}
	defer broker.Close()
	saver, err := linda.NewSaver(rawURL)
	if err != nil {
		return err
	}
	defer saver.Close()

	const key = "retry-demo"
	var mu sync.Mutex
	attempts := 0
	done := false
	linda.RegisterWorkers("print-retry", func(args ...interface{}) error {
		mu.Lock()
		defer mu.Unlock()
		if done {
			fmt.Println("already processed", key)
			linda.Quit()
			return nil
		}
		attempts++
		if attempts == 1 {
			fmt.Println("transient failure for", key)
			return errors.New("transient failure")
		}
		fmt.Println(args...)
		done = true
		linda.Quit()
		return nil
	})
	job := &linda.Job{
		ID: fmt.Sprintf("retry-example-%d", time.Now().UnixNano()), Queue: "examples-retry",
		Retry: 3, CreatedAt: time.Now(),
		Payload: linda.Payload{Class: "print-retry", Args: []interface{}{key, "hello", "Linda"}},
	}
	if err := linda.Enqueue(context.Background(), broker, saver, job, 0); err != nil {
		return err
	}
	if err := linda.Init(linda.Config{
		Queue: job.Queue, Timeout: 30, Interval: 50 * time.Millisecond,
		PollerNum: 1, WorkerNum: 1, RetryDelay: time.Second,
	}, broker, saver); err != nil {
		return err
	}
	defer linda.Close()
	return linda.Run()
}
