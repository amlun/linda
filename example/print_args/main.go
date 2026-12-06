package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/amlun/linda"
	"github.com/sirupsen/logrus"
)

func main() {
	if err := run(); err != nil {
		logrus.Error(err)
		os.Exit(1)
	}
}

func run() error {
	linda.RegisterWorkers("printArgs", printArgs)
	b, err := linda.NewBroker("redis://localhost:6379/")
	if err != nil {
		return err
	}
	defer b.Close()
	s, err := linda.NewSaver("redis://localhost:6379/")
	if err != nil {
		return err
	}
	defer s.Close()
	if err := linda.Init(linda.Config{
		Queue: "test", Timeout: 60, Interval: time.Second, WorkerNum: 4,
	}, b, s); err != nil {
		return err
	}
	defer linda.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGQUIT, syscall.SIGTERM, os.Interrupt)
	defer stop()
	// Cancel this waiter if Run returns before a signal arrives.
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		<-waitCtx.Done()
		linda.Quit()
	}()
	return linda.Run()
}

func printArgs(args ...interface{}) error {
	fmt.Println(args...)
	return nil
}
