// Command redis publishes one job, prints its arguments and exits.
// It is safe to run more than once: each process uses a new job ID, and the
// handler only prints, so a repeated delivery does not change external state.
//
//	go run ./examples/redis
//
// Set LINDA_REDIS_URL to override redis://localhost:6379/0?timeout=1000.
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

	linda.RegisterWorkers("print", func(args ...interface{}) error {
		fmt.Println(args...)
		linda.Quit()
		return nil
	})
	job := &linda.Job{
		ID: fmt.Sprintf("redis-example-%d", time.Now().UnixNano()), Queue: "examples",
		Retry: 3, CreatedAt: time.Now(),
		Payload: linda.Payload{Class: "print", Args: []interface{}{"hello", "Linda"}},
	}
	if err := linda.Enqueue(context.Background(), broker, saver, job, 0); err != nil {
		return err
	}
	if err := linda.Init(linda.Config{
		Queue: "examples", Timeout: 30, Interval: 50 * time.Millisecond,
		PollerNum: 1, WorkerNum: 1,
	}, broker, saver); err != nil {
		return err
	}
	defer linda.Close()
	return linda.Run()
}
