// Command mixed publishes one job through a Redis broker and a PostgreSQL saver.
// NewBroker and NewSaver each open their own connection, so Enqueue saves the
// job and then publishes its ID as two operations. There is no transaction
// across the two stores. examples/postgres uses one NewPostgres store when both
// sides are PostgreSQL and those writes should commit together.
//
//	LINDA_POSTGRES_URL='postgres://linda:password@localhost:5432/jobs?sslmode=disable' \
//	  go run ./examples/mixed -migrate
//
// Redis defaults to localhost:6379. Set LINDA_REDIS_URL to override it. Pass
// -migrate only when creating Linda's tables in the saver's schema. The handler
// only prints, so a repeated delivery does not change external state.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/amlun/linda"
)

func main() {
	migrate := flag.Bool("migrate", false, "create Linda tables in the saver's existing schema")
	flag.Parse()
	if err := run(*migrate); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(migrate bool) error {
	brokerURL := os.Getenv("LINDA_REDIS_URL")
	if brokerURL == "" {
		brokerURL = "redis://localhost:6379/0?timeout=1000"
	}
	saverURL := os.Getenv("LINDA_POSTGRES_URL")
	if saverURL == "" {
		return fmt.Errorf("set LINDA_POSTGRES_URL to a PostgreSQL connection URL")
	}
	broker, err := linda.NewBroker(brokerURL)
	if err != nil {
		return err
	}
	defer broker.Close()
	saver, err := linda.NewSaver(saverURL)
	if err != nil {
		return err
	}
	defer saver.Close()
	if migrate {
		migrator, ok := saver.(interface{ Migrate(context.Context) error })
		if !ok {
			return fmt.Errorf("saver does not support Migrate")
		}
		if err := migrator.Migrate(context.Background()); err != nil {
			return err
		}
	}

	const class = "print-mixed"
	linda.RegisterWorkers(class, func(args ...interface{}) error {
		fmt.Println(args...)
		linda.Quit()
		return nil
	})
	queue := fmt.Sprintf("mixed-example-%d", time.Now().UnixNano())
	job := &linda.Job{
		ID: queue + "-job", Queue: queue, Retry: 3, CreatedAt: time.Now(),
		Payload: linda.Payload{Class: class, Args: []interface{}{"hello", "mixed"}},
	}
	if err := linda.Enqueue(context.Background(), broker, saver, job, 0); err != nil {
		return err
	}
	if err := linda.Init(linda.Config{
		Queue: queue, Timeout: 60, Interval: 100 * time.Millisecond,
		PollerNum: 1, WorkerNum: 1,
	}, broker, saver); err != nil {
		return err
	}
	defer linda.Close()
	return linda.Run()
}
