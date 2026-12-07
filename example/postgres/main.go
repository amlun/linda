// Command postgres publishes one job through one PostgreSQL store so the saved
// record and the queue ID commit together, then prints its arguments and exits.
// examples/postgres is the same transactional program.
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
	b, s := store.Broker(), store.Saver()
	defer b.Close()
	defer s.Close()
	queue := fmt.Sprintf("postgres-example-%d", time.Now().UnixNano())
	job := &linda.Job{
		ID: queue + "-job", Queue: queue, Retry: 3, CreatedAt: time.Now(),
		Payload: linda.Payload{Class: "print-postgres-args", Args: []interface{}{"hello", "PostgreSQL"}},
	}
	if err := linda.Enqueue(ctx, b, s, job, 0); err != nil {
		return err
	}
	linda.RegisterWorkers(job.Payload.Class, func(args ...interface{}) error {
		fmt.Println(args...)
		linda.Quit()
		return nil
	})
	if err := linda.Init(linda.Config{
		Queue: queue, Timeout: 60, Interval: 100 * time.Millisecond,
		PollerNum: 2, WorkerNum: 2,
	}, b, s); err != nil {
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
