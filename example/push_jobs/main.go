package main

import (
	"os"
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

	job := &linda.Job{
		ID: "1", Queue: "test", Period: 60, Retry: 3,
		CreatedAt: time.Now(),
		Payload: linda.Payload{
			Class: "printArgs",
			Args:  []interface{}{"a", "b", "c"},
		},
	}
	// Store the payload before publishing its ID.
	if err := s.Put(job); err != nil {
		return err
	}
	return b.Push(job.Queue, job.ID)
}
