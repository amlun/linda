// Command delayed publishes a job that becomes eligible after two seconds.
// The handler prints its arguments and exits. Printing is safe to repeat if
// the reservation is recovered and the job runs again.
//
//	go run ./examples/delayed
//
// Set LINDA_REDIS_URL to override the local Redis default.
package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/amlun/linda"
)

func main() {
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

	linda.RegisterWorkers("print-delayed", func(args ...interface{}) error {
		fmt.Println(args...)
		linda.Quit()
		return nil
	})
	job := &linda.Job{
		ID: fmt.Sprintf("delayed-example-%d", time.Now().UnixNano()), Queue: "examples-delayed",
		Retry: 3, CreatedAt: time.Now(),
		Payload: linda.Payload{Class: "print-delayed", Args: []interface{}{"hello", "after", "2s"}},
	}
	if err := linda.Enqueue(context.Background(), broker, saver, job, 2); err != nil {
		return err
	}
	fmt.Println("published; waiting for the delay")
	if err := linda.Init(linda.Config{
		Queue: job.Queue, Timeout: 30, Interval: 50 * time.Millisecond,
		PollerNum: 1, WorkerNum: 1,
	}, broker, saver); err != nil {
		return err
	}
	defer linda.Close()
	return linda.Run()
}
