package redis

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestRedisBrokerRejectsQueueKeyCollisions(t *testing.T) {
	for _, suffix := range []string{":reserved", ":delayed"} {
		for _, populated := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/populated=%t", suffix, populated), func(t *testing.T) {
				broker, server := newRedisTestBroker(t)
				const parent = "emails"
				if populated {
					if err := broker.Push(parent, "reserved-job"); err != nil {
						t.Fatal(err)
					}
					if id, err := broker.Reserve(parent, 60); err != nil || id != "reserved-job" {
						t.Fatalf("parent Reserve = %q, %v", id, err)
					}
					if err := broker.Push(parent, "ready-job"); err != nil {
						t.Fatal(err)
					}
					if err := broker.Later(parent, "delayed-job", 3600); err != nil {
						t.Fatal(err)
					}
				}
				queue := parent + suffix
				for _, operation := range []struct {
					name string
					call func() error
				}{
					{"push", func() error { return broker.Push(queue, "id") }},
					{"push_context", func() error { return broker.PushContext(context.Background(), queue, "id") }},
					{"later", func() error { return broker.Later(queue, "id", 0) }},
					{"later_context", func() error { return broker.LaterContext(context.Background(), queue, "id", 0) }},
					{"reserve", func() error { _, err := broker.Reserve(queue, 60); return err }},
					{"pop", func() error { _, err := broker.Reserve(queue, 0); return err }},
					{"delete", func() error { return broker.Delete(queue, "id") }},
					{"release", func() error { return broker.Release(queue, "id", 0) }},
				} {
					t.Run(operation.name, func(t *testing.T) {
						before := server.CommandCount()
						if err := operation.call(); err == nil || !strings.Contains(err.Error(), "must not end with") {
							t.Fatalf("operation error = %v; want reserved queue suffix error", err)
						}
						if got := server.CommandCount() - before; got != 0 {
							t.Fatalf("invalid queue reached Redis: %d commands", got)
						}
					})
				}
				before := server.CommandCount()
				broker.MigrateExpiredJobs(queue)
				if got := server.CommandCount() - before; got != 0 {
					t.Fatalf("invalid migration queue reached Redis: %d commands", got)
				}
				if !populated {
					if keys := server.Keys(); len(keys) != 0 {
						t.Fatalf("rejected operations created keys: %v", keys)
					}
					return
				}
				assertRedisList(t, server, fmt.Sprintf(QueueName, parent), []string{"ready-job"})
				if _, err := server.ZScore(fmt.Sprintf(ReservedQueueName, parent), "reserved-job"); err != nil {
					t.Fatalf("parent reservation changed: %v", err)
				}
				if _, err := server.ZScore(fmt.Sprintf(DelayedQueueName, parent), "delayed-job"); err != nil {
					t.Fatalf("parent delayed job changed: %v", err)
				}
			})
		}
	}
}

func TestRedisSaverAllowsBrokerReservedQueueSuffixes(t *testing.T) {
	saver, _ := newRedisTestSaver(t)
	for _, suffix := range []string{":reserved", ":delayed"} {
		t.Run(suffix, func(t *testing.T) {
			job := redisTestJob()
			job.ID += suffix
			job.Queue += suffix
			if err := saver.Put(job); err != nil {
				t.Fatal(err)
			}
			if got, err := saver.Get(job.ID); err != nil || !reflect.DeepEqual(got, job) {
				t.Fatalf("Get = %#v, %v; want %#v", got, err, job)
			}
		})
	}
}

func TestRedisBrokerAllowsNonconflictingQueueNames(t *testing.T) {
	broker, server := newRedisTestBroker(t)
	for _, queue := range []string{
		"emails:priority", "emails:reserved:priority", "emails:delayed:priority",
		"emails:reservedish", "emails:delayedish", "reserved", "delayed", "emails:RESERVED",
	} {
		t.Run(queue, func(t *testing.T) {
			if err := broker.Push(queue, "id"); err != nil {
				t.Fatal(err)
			}
			assertRedisList(t, server, fmt.Sprintf(QueueName, queue), []string{"id"})
			if id, err := broker.Reserve(queue, 60); err != nil || id != "id" {
				t.Fatalf("Reserve = %q, %v", id, err)
			}
			if err := broker.Release(queue, "id", 0); err != nil {
				t.Fatal(err)
			}
			broker.MigrateExpiredJobs(queue)
			if id, err := broker.Reserve(queue, 60); err != nil || id != "id" {
				t.Fatalf("Reserve after release = %q, %v", id, err)
			}
			if err := broker.Delete(queue, "id"); err != nil {
				t.Fatal(err)
			}
			if id, err := broker.Reserve(queue, 0); err != nil || id != "" {
				t.Fatalf("Reserve after acknowledgment = %q, %v", id, err)
			}
		})
	}
}
