// Command postgres publishes one job through a single PostgreSQL store, prints its
// arguments, and exits. NewPostgres is what makes Enqueue and completion commit
// the saved job and the queue ID together. example/postgres remains a supported
// entry point for that same transactional flow. A Redis broker, or two independent
// PostgreSQL connections, cannot use it; see examples/mixed.
//
//	LINDA_POSTGRES_URL='postgres://linda:password@localhost:5432/jobs?sslmode=disable' \
//	  go run ./examples/postgres -migrate
//
// Pass -migrate only when creating Linda's tables. The handler only prints, so
// a repeated delivery does not change external state.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/amlun/linda"
)

func main() {
	migrate := flag.Bool("migrate", false, "create Linda tables in the configured existing schema")
	flag.Parse()
	if err := run(*migrate); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(migrate bool) error {
	rawURL := os.Getenv("LINDA_POSTGRES_URL")
	if rawURL == "" {
		return fmt.Errorf("set LINDA_POSTGRES_URL to a PostgreSQL connection URL")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	store, err := linda.NewPostgres(ctx, rawURL)
	if err != nil {
		return err
	}
	defer store.Close()
	if migrate {
		if err := store.Migrate(ctx); err != nil {
			return err
		}
	}
	broker, saver := store.Broker(), store.Saver()
	defer broker.Close()
	defer saver.Close()
	queue := fmt.Sprintf("postgres-example-%d", time.Now().UnixNano())
	job := &linda.Job{
		ID: queue + "-job", Queue: queue, Retry: 3, CreatedAt: time.Now(),
		Payload: linda.Payload{Class: "print-postgres-args", Args: []interface{}{"hello", "PostgreSQL"}},
	}
	if err := linda.Enqueue(ctx, broker, saver, job, 0); err != nil {
		return err
	}
	linda.RegisterWorkers(job.Payload.Class, func(args ...interface{}) error {
		fmt.Println(args...)
		linda.Quit()
		return nil
	})
	if err := linda.Init(linda.Config{
		Queue: queue, Timeout: 60, Interval: 100 * time.Millisecond,
		PollerNum: 1, WorkerNum: 1,
	}, broker, saver); err != nil {
		return err
	}
	defer linda.Close()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			linda.Quit()
		case <-done:
		}
	}()
	return linda.Run()
}
