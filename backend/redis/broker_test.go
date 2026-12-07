package redis

import (
	"context"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestRedisBrokerCloseAndUnconnected(t *testing.T) {
	for _, broker := range []*Broker{nil, {}} {
		for i := 0; i < 2; i++ {
			if err := broker.Close(); err != nil {
				t.Fatal(err)
			}
		}
		for _, call := range []func() error{
			func() error { return broker.Push("queue", "id") },
			func() error { return broker.Later("queue", "id", 1) },
			func() error { return broker.Delete("queue", "id") },
			func() error { return broker.Release("queue", "id", 1) },
			func() error { _, err := broker.Reserve("queue", 1); return err },
			func() error { _, err := broker.ReserveReady("queue", 1); return err },
			func() error { _, err := broker.QueueStats(context.Background(), "queue"); return err },
			func() error { _, err := broker.Cancel(context.Background(), "queue", "id"); return err },
		} {
			if err := call(); !errors.Is(err, errRedisNotConnected) {
				t.Fatalf("unconnected operation = %v; want not-connected error", err)
			}
		}
		broker.MigrateExpiredJobs("queue") // No error return; must not panic.
	}
	var broker *Broker
	if err := broker.Connect("redis://localhost", time.Second); err == nil {
		t.Fatal("nil broker Connect succeeded")
	}
	connected, _ := newRedisTestBroker(t)
	if err := connected.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := connected.Reserve("queue", 0); !errors.Is(err, errRedisNotConnected) {
		t.Fatalf("Reserve after Close = %v", err)
	}
}

func TestRedisBrokerEmptyReserve(t *testing.T) {
	broker, _ := newRedisTestBroker(t)
	for _, timeout := range []int64{0, 60} {
		for i := 0; i < 2; i++ {
			if id, err := broker.Reserve("empty", timeout); id != "" || err != nil {
				t.Fatalf("Reserve(empty, %d) = %q, %v; want empty, nil", timeout, id, err)
			}
		}
	}
}

func TestRedisBrokerReserveFIFOAndAcknowledge(t *testing.T) {
	broker, server := newRedisTestBroker(t)
	queue := "fifo"
	for _, id := range []string{"first", "second", "third"} {
		if err := broker.Push(queue, id); err != nil {
			t.Fatal(err)
		}
	}
	before := time.Now().Unix()
	if id, err := broker.Reserve(queue, 60); err != nil || id != "first" {
		t.Fatalf("Reserve = %q, %v; want first", id, err)
	}
	score, err := server.ZScore(fmt.Sprintf(ReservedQueueName, queue), "first")
	if err != nil || score < float64(before+60) || score > float64(time.Now().Unix()+60) {
		t.Fatalf("reservation expiry = %v, %v", score, err)
	}
	if id, err := broker.Reserve(queue, 0); err != nil || id != "second" {
		t.Fatalf("Reserve without timeout = %q, %v; want second", id, err)
	}
	reserved, err := server.SortedSet(fmt.Sprintf(ReservedQueueName, queue))
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := reserved["second"]; exists {
		t.Fatal("zero-timeout reservation added a reserved member")
	}
	assertRedisList(t, server, fmt.Sprintf(QueueName, queue), []string{"third"})
	for i := 0; i < 2; i++ {
		if err := broker.Delete(queue, "first"); err != nil {
			t.Fatal(err)
		}
	}
	if server.Exists(fmt.Sprintf(ReservedQueueName, queue)) {
		t.Fatal("acknowledged reservation was not removed")
	}
}

func TestRedisBrokerLaterAndRelease(t *testing.T) {
	broker, server := newRedisTestBroker(t)
	queue := "scheduled"
	if err := broker.Later(queue, "future", 3600); err != nil {
		t.Fatal(err)
	}
	if err := broker.Later(queue, "due", 0); err != nil {
		t.Fatal(err)
	}
	if id, err := broker.Reserve(queue, 0); err != nil || id != "" {
		t.Fatalf("delayed job became ready without migration: %q, %v", id, err)
	}
	broker.MigrateExpiredJobs(queue)
	if id, err := broker.Reserve(queue, 60); err != nil || id != "due" {
		t.Fatalf("Reserve migrated job = %q, %v", id, err)
	}
	if err := broker.Release(queue, "due", 0); err != nil {
		t.Fatal(err)
	}
	if server.Exists(fmt.Sprintf(ReservedQueueName, queue)) {
		t.Fatal("released job is still reserved")
	}
	if _, err := server.ZScore(fmt.Sprintf(DelayedQueueName, queue), "due"); err != nil {
		t.Fatalf("released job is not delayed: %v", err)
	}
	broker.MigrateExpiredJobs(queue)
	if id, err := broker.Reserve(queue, 0); err != nil || id != "due" {
		t.Fatalf("Reserve released job = %q, %v", id, err)
	}
	if id, err := broker.Reserve(queue, 0); err != nil || id != "" {
		t.Fatalf("future job became available: %q, %v", id, err)
	}
	if _, err := server.ZScore(fmt.Sprintf(DelayedQueueName, queue), "future"); err != nil {
		t.Fatalf("future job was removed: %v", err)
	}
	// A timed-out reservation is returned by the next migration.
	if err := broker.Push(queue, "expired-reservation"); err != nil {
		t.Fatal(err)
	}
	if _, err := broker.Reserve(queue, 60); err != nil {
		t.Fatal(err)
	}
	if _, err := server.ZAdd(fmt.Sprintf(ReservedQueueName, queue), float64(time.Now().Unix()-1), "expired-reservation"); err != nil {
		t.Fatal(err)
	}
	broker.MigrateExpiredJobs(queue)
	if id, err := broker.Reserve(queue, 0); err != nil || id != "expired-reservation" {
		t.Fatalf("Reserve expired reservation = %q, %v", id, err)
	}
}

func TestRedisBrokerMigrationBoundedFIFO(t *testing.T) {
	broker, server := newRedisTestBroker(t)
	queue := "batches"
	now := time.Now().Unix()
	const jobsPerSource = 2*redisMigrationBatchSize + 5
	for _, source := range []struct{ format, prefix string }{{DelayedQueueName, "d"}, {ReservedQueueName, "r"}} {
		key := fmt.Sprintf(source.format, queue)
		// Insert in reverse order, with ties, so the assertion verifies Redis's
		// score/member ordering rather than Go insertion order.
		for i := jobsPerSource - 1; i >= 0; i-- {
			if _, err := server.ZAdd(key, float64(now-100+int64(i/3)), fmt.Sprintf("%s%03d", source.prefix, i)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := server.ZAdd(key, float64(now+3600), source.prefix+"-future"); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"ready-first"}
	if err := broker.Push(queue, want[0]); err != nil {
		t.Fatal(err)
	}
	for start := 0; start < jobsPerSource; start += redisMigrationBatchSize {
		end := start + redisMigrationBatchSize
		if end > jobsPerSource {
			end = jobsPerSource
		}
		broker.MigrateExpiredJobs(queue)
		for _, prefix := range []string{"d", "r"} {
			for i := start; i < end; i++ {
				want = append(want, fmt.Sprintf("%s%03d", prefix, i))
			}
		}
		assertRedisList(t, server, fmt.Sprintf(QueueName, queue), want)
		for _, format := range []string{DelayedQueueName, ReservedQueueName} {
			remaining, err := server.SortedSet(fmt.Sprintf(format, queue))
			if err != nil || len(remaining) != jobsPerSource-end+1 {
				t.Fatalf("remaining %s = %d, %v; want %d including future job", format, len(remaining), err, jobsPerSource-end+1)
			}
		}
	}
	broker.MigrateExpiredJobs(queue)
	assertRedisList(t, server, fmt.Sprintf(QueueName, queue), want)
	for _, expected := range want {
		if id, err := broker.Reserve(queue, 0); err != nil || id != expected {
			t.Fatalf("Reserve = %q, %v; want %q", id, err, expected)
		}
	}
	if id, err := broker.Reserve(queue, 0); id != "" || err != nil {
		t.Fatalf("drained Reserve = %q, %v", id, err)
	}
}

func TestRedisBrokerScriptsCacheAndReload(t *testing.T) {
	for _, operation := range []string{"reserve", "release", "migrate", "reserve-ready"} {
		t.Run(operation, func(t *testing.T) {
			broker, server := newRedisTestBroker(t)
			conn := redisTestConn(t, redisTestURL(server))
			commands := recordRedisCommands(server)
			var coldCommands, warmCommands int
			for _, phase := range []string{"cold", "warm", "flushed"} {
				if phase == "flushed" {
					mustRedisCommand(t, conn, "SCRIPT", "FLUSH")
				}
				switch operation {
				case "reserve":
					mustRedisCommand(t, conn, "RPUSH", fmt.Sprintf(QueueName, "scripts"), "id")
				case "release":
					mustRedisCommand(t, conn, "ZADD", fmt.Sprintf(ReservedQueueName, "scripts"), 1, "id")
				case "migrate":
					mustRedisCommand(t, conn, "ZADD", fmt.Sprintf(DelayedQueueName, "scripts"), 1, "id")
				case "reserve-ready":
					mustRedisCommand(t, conn, "RPUSH", fmt.Sprintf(QueueName, "scripts"), "id")
				}
				beforeCommands, beforeCount := len(commands()), server.CommandCount()
				switch operation {
				case "reserve":
					if id, err := broker.Reserve("scripts", 60); err != nil || id != "id" {
						t.Fatalf("%s Reserve = %q, %v", phase, id, err)
					}
				case "release":
					if err := broker.Release("scripts", "id", 0); err != nil {
						t.Fatal(err)
					}
				case "migrate":
					broker.MigrateExpiredJobs("scripts")
				case "reserve-ready":
					if id, err := broker.ReserveReady("scripts", 60); err != nil || id != "id" {
						t.Fatalf("%s ReserveReady = %q, %v", phase, id, err)
					}
				}
				var got []string
				for _, command := range commands()[beforeCommands:] {
					if command == "EVAL" || command == "EVALSHA" {
						got = append(got, command)
					}
				}
				want := []string{"EVALSHA"}
				if phase != "warm" {
					want = append(want, "EVAL")
				}
				if operation == "migrate" {
					want = append(want, "EVALSHA") // The reserved source uses the same script.
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("%s script commands = %v; want %v", phase, got, want)
				}
				if phase == "cold" {
					coldCommands = server.CommandCount() - beforeCount
				} else if phase == "warm" {
					warmCommands = server.CommandCount() - beforeCount
				}
			}
			if coldCommands != warmCommands+1 {
				t.Fatalf("cold/warm commands = %d/%d; want exactly one cold NOSCRIPT fallback", coldCommands, warmCommands)
			}
		})
	}
}

func TestRedisBrokerScriptErrorsPreserveJobs(t *testing.T) {
	t.Run("reserve_destination", func(t *testing.T) {
		broker, server := newRedisTestBroker(t)
		if err := broker.Push("errors", "id"); err != nil {
			t.Fatal(err)
		}
		server.Set(fmt.Sprintf(ReservedQueueName, "errors"), "wrong-type")
		if _, err := broker.Reserve("errors", 60); err == nil || !strings.Contains(err.Error(), "WRONGTYPE") {
			t.Fatalf("Reserve = %v; want Redis WRONGTYPE", err)
		}
		assertRedisList(t, server, fmt.Sprintf(QueueName, "errors"), []string{"id"})
	})
	t.Run("release_destination", func(t *testing.T) {
		broker, server := newRedisTestBroker(t)
		reserved := fmt.Sprintf(ReservedQueueName, "errors")
		if _, err := server.ZAdd(reserved, 1, "id"); err != nil {
			t.Fatal(err)
		}
		server.Set(fmt.Sprintf(DelayedQueueName, "errors"), "wrong-type")
		if err := broker.Release("errors", "id", 0); err == nil {
			t.Fatal("Release swallowed Redis error")
		}
		if _, err := server.ZScore(reserved, "id"); err != nil {
			t.Fatalf("failed release lost reserved job: %v", err)
		}
	})
	t.Run("release_source", func(t *testing.T) {
		broker, server := newRedisTestBroker(t)
		server.Set(fmt.Sprintf(ReservedQueueName, "errors"), "wrong-type")
		if err := broker.Release("errors", "id", 0); err == nil {
			t.Fatal("Release swallowed Redis error")
		}
		if server.Exists(fmt.Sprintf(DelayedQueueName, "errors")) {
			t.Fatal("failed release added a duplicate delayed job")
		}
	})
	t.Run("migration_destination", func(t *testing.T) {
		broker, server := newRedisTestBroker(t)
		delayed := fmt.Sprintf(DelayedQueueName, "errors")
		if _, err := server.ZAdd(delayed, 1, "id"); err != nil {
			t.Fatal(err)
		}
		server.Set(fmt.Sprintf(QueueName, "errors"), "wrong-type")
		broker.MigrateExpiredJobs("errors")
		if _, err := server.ZScore(delayed, "id"); err != nil {
			t.Fatalf("failed migration lost job: %v", err)
		}
	})
}

func TestRedisBrokerErrorsAndInvalidArguments(t *testing.T) {
	broker, server := newRedisTestBroker(t)
	for _, operation := range []struct {
		name string
		call func() error
	}{
		{"empty_queue_push", func() error { return broker.Push("", "id") }},
		{"empty_id_push", func() error { return broker.Push("queue", "") }},
		{"empty_queue_reserve", func() error { _, err := broker.Reserve("", 0); return err }},
		{"negative_reserve", func() error { _, err := broker.Reserve("queue", -1); return err }},
		{"overflow_reserve", func() error { _, err := broker.Reserve("queue", math.MaxInt64); return err }},
		{"empty_id_delete", func() error { return broker.Delete("queue", "") }},
		{"empty_queue_delete", func() error { return broker.Delete("", "id") }},
		{"empty_id_later", func() error { return broker.Later("queue", "", 0) }},
		{"empty_queue_later", func() error { return broker.Later("", "id", 0) }},
		{"negative_later", func() error { return broker.Later("queue", "id", -1) }},
		{"overflow_later", func() error { return broker.Later("queue", "id", math.MaxInt64) }},
		{"empty_id_release", func() error { return broker.Release("queue", "", 0) }},
		{"empty_queue_release", func() error { return broker.Release("", "id", 0) }},
		{"negative_release", func() error { return broker.Release("queue", "id", -1) }},
		{"overflow_release", func() error { return broker.Release("queue", "id", math.MaxInt64) }},
	} {
		t.Run(operation.name, func(t *testing.T) {
			before := server.CommandCount()
			if err := operation.call(); err == nil {
				t.Fatal("invalid arguments were accepted")
			}
			if got := server.CommandCount() - before; got != 0 {
				t.Fatalf("invalid arguments reached Redis: %d commands", got)
			}
		})
	}
	server.SetError("ERR injected backend error")
	for _, operation := range []func() error{
		func() error { return broker.Push("queue", "id") },
		func() error { return broker.Later("queue", "id", 1) },
		func() error { return broker.Delete("queue", "id") },
		func() error { return broker.Release("queue", "id", 1) },
		func() error { _, err := broker.Reserve("queue", 0); return err },
		func() error { _, err := broker.Reserve("queue", 60); return err },
	} {
		if err := operation(); err == nil || !strings.Contains(err.Error(), "injected backend error") {
			t.Fatalf("operation did not return backend error: %v", err)
		}
	}
}

func TestRedisBrokerMalformedEmptyJobID(t *testing.T) {
	for _, timeout := range []int64{0, 60} {
		t.Run(fmt.Sprint(timeout), func(t *testing.T) {
			broker, server := newRedisTestBroker(t)
			conn := redisTestConn(t, redisTestURL(server))
			mustRedisCommand(t, conn, "RPUSH", fmt.Sprintf(QueueName, "malformed"), "", "valid")
			if _, err := broker.Reserve("malformed", timeout); err == nil {
				t.Fatal("empty stored job ID was accepted as a valid reservation")
			}
			if id, err := broker.Reserve("malformed", timeout); err != nil || id != "valid" {
				t.Fatalf("Reserve after malformed member = %q, %v", id, err)
			}
			reservedKey := fmt.Sprintf(ReservedQueueName, "malformed")
			if server.Exists(reservedKey) {
				members, err := server.SortedSet(reservedKey)
				if err != nil {
					t.Fatal(err)
				}
				if _, exists := members[""]; exists {
					t.Fatal("empty job ID was added to reserved queue")
				}
			}
		})
	}
}
