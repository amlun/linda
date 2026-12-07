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

	"github.com/alicebob/miniredis/v2"
	"github.com/amlun/linda/backend"
	"github.com/gomodule/redigo/redis"
)

func TestRedisQueueStatsAndCancel(t *testing.T) {
	broker, server := newRedisTestBroker(t)
	queue := "inspect"
	depth, err := broker.QueueStats(context.Background(), queue)
	if err != nil || depth != (backend.QueueDepth{}) {
		t.Fatalf("empty stats = %+v, %v", depth, err)
	}
	for _, id := range []string{"ready-1", "ready-2"} {
		if err := broker.Push(queue, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := broker.Later(queue, "future", 3600); err != nil {
		t.Fatal(err)
	}
	conn := redisTestConn(t, redisTestURL(server))
	past := time.Now().Unix() - 30
	mustRedisCommand(t, conn, "ZADD", fmt.Sprintf(DelayedQueueName, queue), past, "due")
	mustRedisCommand(t, conn, "ZADD", fmt.Sprintf(ReservedQueueName, queue), past, "expired")
	if id, err := broker.Reserve(queue, 60); err != nil || id != "ready-1" {
		t.Fatalf("Reserve = %q, %v", id, err)
	}
	depth, err = broker.QueueStats(context.Background(), queue)
	if err != nil {
		t.Fatal(err)
	}
	// ready-2 is waiting, "due" and "expired" are claimable, ready-1 is leased,
	// and "future" is not due yet.
	if depth != (backend.QueueDepth{Ready: 3, Reserved: 1, Delayed: 1}) {
		t.Fatalf("stats = %+v", depth)
	}

	removed, err := broker.Cancel(context.Background(), queue, "ready-1")
	if err != nil || removed {
		t.Fatalf("Cancel(live reservation) = %v, %v", removed, err)
	}
	if _, err := server.ZScore(fmt.Sprintf(ReservedQueueName, queue), "ready-1"); err != nil {
		t.Fatalf("cancel removed a live reservation: %v", err)
	}
	if err := broker.Push(queue, "ready-2"); err != nil {
		t.Fatal(err)
	}
	removed, err = broker.Cancel(context.Background(), queue, "ready-2")
	if err != nil || !removed {
		t.Fatalf("Cancel(ready) = %v, %v", removed, err)
	}
	removed, err = broker.Cancel(context.Background(), queue, "ready-2")
	if err != nil || removed {
		t.Fatalf("second Cancel = %v, %v", removed, err)
	}
	removed, err = broker.Cancel(context.Background(), queue, "future")
	if err != nil || !removed {
		t.Fatalf("Cancel(delayed) = %v, %v", removed, err)
	}
	if _, err := server.ZScore(fmt.Sprintf(ReservedQueueName, queue), "ready-1"); err != nil {
		t.Fatal("cancelling other IDs removed the live reservation")
	}
	depth, err = broker.QueueStats(context.Background(), queue)
	if err != nil || depth.Delayed != 0 || depth.Reserved != 1 {
		t.Fatalf("stats after cancel = %+v, %v", depth, err)
	}
}

func TestRedisCancelLeavesSavedRecord(t *testing.T) {
	broker, server := newRedisTestBroker(t)
	saver := &Saver{}
	if err := saver.Connect(redisTestURL(server), time.Second); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { saver.Close() })
	job := &backend.Job{ID: "saved", Queue: "inspect", Payload: backend.Payload{Class: "print"}}
	if err := saver.Put(job); err != nil {
		t.Fatal(err)
	}
	if err := broker.Push(job.Queue, job.ID); err != nil {
		t.Fatal(err)
	}
	removed, err := broker.Cancel(context.Background(), job.Queue, job.ID)
	if err != nil || !removed {
		t.Fatalf("Cancel = %v, %v", removed, err)
	}
	got, err := saver.Get(job.ID)
	if err != nil || got.ID != job.ID {
		t.Fatalf("saved record after cancel = %#v, %v", got, err)
	}
}

func TestRedisCancelRemovesDuplicateReadyIDs(t *testing.T) {
	broker, server := newRedisTestBroker(t)
	queue := "duplicates"
	for range 3 {
		if err := broker.Push(queue, "same"); err != nil {
			t.Fatal(err)
		}
	}
	if err := broker.Push(queue, "other"); err != nil {
		t.Fatal(err)
	}
	removed, err := broker.Cancel(context.Background(), queue, "same")
	if err != nil || !removed {
		t.Fatalf("Cancel = %v, %v", removed, err)
	}
	assertRedisList(t, server, fmt.Sprintf(QueueName, queue), []string{"other"})
}

func TestRedisInspectRejectsInvalidInput(t *testing.T) {
	broker, _ := newRedisTestBroker(t)
	ctx := context.Background()
	for _, call := range []func() error{
		func() error { _, err := broker.QueueStats(ctx, ""); return err },
		func() error { _, err := broker.QueueStats(ctx, "mail:reserved"); return err },
		func() error { _, err := broker.Cancel(ctx, "mail:delayed", "id"); return err },
		func() error { _, err := broker.Cancel(ctx, "mail", ""); return err },
		func() error { _, err := broker.ReserveReady("", 0); return err },
		func() error { _, err := broker.ReserveReady("mail:reserved", 1); return err },
		func() error { _, err := broker.ReserveReady("mail", -1); return err },
		func() error { _, err := broker.ReserveReady("mail", math.MaxInt64); return err },
	} {
		if err := call(); err == nil {
			t.Fatal("invalid inspect call succeeded")
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := broker.QueueStats(cancelled, "mail"); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled stats error = %v", err)
	}
	if _, err := broker.Cancel(nil, "mail", "id"); err == nil {
		t.Fatal("nil cancel context succeeded")
	}
}

func TestRedisReserveReadyMatchesSeparateMigration(t *testing.T) {
	seeds := []struct {
		name    string
		timeout int64
		seed    func(t *testing.T, server *miniredis.Miniredis, queue string)
	}{
		{name: "empty", timeout: 60},
		{name: "fifo", timeout: 60, seed: func(t *testing.T, server *miniredis.Miniredis, queue string) {
			pushRedisIDs(t, server, queue, "first", "second", "third")
		}},
		{name: "pop without reservation", timeout: 0, seed: func(t *testing.T, server *miniredis.Miniredis, queue string) {
			pushRedisIDs(t, server, queue, "first", "second")
		}},
		{name: "due work waits behind ready IDs", timeout: 60, seed: func(t *testing.T, server *miniredis.Miniredis, queue string) {
			pushRedisIDs(t, server, queue, "already")
			score := time.Now().Unix() - 15
			conn := dialRedis(t, server)
			mustRedisCommand(t, conn, "ZADD", fmt.Sprintf(DelayedQueueName, queue), score, "delayed")
			mustRedisCommand(t, conn, "ZADD", fmt.Sprintf(ReservedQueueName, queue), score, "reserved")
		}},
		{name: "batch limit", timeout: 30, seed: func(t *testing.T, server *miniredis.Miniredis, queue string) {
			conn := dialRedis(t, server)
			args := []interface{}{fmt.Sprintf(DelayedQueueName, queue)}
			score := time.Now().Unix() - 5
			for i := range 150 {
				args = append(args, score, fmt.Sprintf("job-%03d", i))
			}
			mustRedisCommand(t, conn, "ZADD", args...)
		}},
	}
	for _, tc := range seeds {
		t.Run(tc.name, func(t *testing.T) {
			separateBroker, separateServer := newRedisTestBroker(t)
			combinedBroker, combinedServer := newRedisTestBroker(t)
			const queue = "parity"
			if tc.seed != nil {
				tc.seed(t, separateServer, queue)
				tc.seed(t, combinedServer, queue)
			}
			separateBroker.MigrateExpiredJobs(queue)
			separateID, separateErr := separateBroker.Reserve(queue, tc.timeout)
			combinedID, combinedErr := combinedBroker.ReserveReady(queue, tc.timeout)
			if (separateErr == nil) != (combinedErr == nil) || separateID != combinedID {
				t.Fatalf("separate = %q, %v; combined = %q, %v", separateID, separateErr, combinedID, combinedErr)
			}
			if !reflect.DeepEqual(readyIDs(t, separateServer, queue), readyIDs(t, combinedServer, queue)) {
				t.Fatalf("ready lists differ: separate %v combined %v", readyIDs(t, separateServer, queue), readyIDs(t, combinedServer, queue))
			}
			if !scoresClose(sortedMembers(t, separateServer, fmt.Sprintf(DelayedQueueName, queue)), sortedMembers(t, combinedServer, fmt.Sprintf(DelayedQueueName, queue))) {
				t.Fatal("delayed sets differ")
			}
			if !scoresClose(sortedMembers(t, separateServer, fmt.Sprintf(ReservedQueueName, queue)), sortedMembers(t, combinedServer, fmt.Sprintf(ReservedQueueName, queue))) {
				t.Fatal("reserved sets differ")
			}
		})
	}
}

func TestRedisReserveReadyPreservesJobsWhenReadyKeyHasWrongType(t *testing.T) {
	broker, server := newRedisTestBroker(t)
	const queue = "errors"
	delayed := fmt.Sprintf(DelayedQueueName, queue)
	if _, err := server.ZAdd(delayed, float64(time.Now().Unix()-1), "id"); err != nil {
		t.Fatal(err)
	}
	server.Set(fmt.Sprintf(QueueName, queue), "wrong-type")
	if _, err := broker.ReserveReady(queue, 60); err == nil || !strings.Contains(err.Error(), "WRONGTYPE") {
		t.Fatalf("ReserveReady = %v; want Redis WRONGTYPE", err)
	}
	if _, err := server.ZScore(delayed, "id"); err != nil {
		t.Fatalf("failed reserve-ready lost delayed job: %v", err)
	}
}

func TestRedisReserveReadyUsesOneScript(t *testing.T) {
	broker, server := newRedisTestBroker(t)
	const queue = "cycles"
	if err := broker.Push(queue, "job"); err != nil {
		t.Fatal(err)
	}
	if _, err := broker.ReserveReady(queue, 60); err != nil {
		t.Fatal(err)
	}
	if err := broker.Delete(queue, "job"); err != nil {
		t.Fatal(err)
	}
	if err := broker.Push(queue, "job"); err != nil {
		t.Fatal(err)
	}
	commands := recordRedisCommands(server)
	before := len(commands())
	if id, err := broker.ReserveReady(queue, 60); err != nil || id != "job" {
		t.Fatalf("warm ReserveReady = %q, %v", id, err)
	}
	var scripts []string
	for _, command := range commands()[before:] {
		if command == "EVAL" || command == "EVALSHA" {
			scripts = append(scripts, command)
		}
	}
	if !reflect.DeepEqual(scripts, []string{"EVALSHA"}) {
		t.Fatalf("warm ReserveReady script commands = %v; want one EVALSHA", scripts)
	}
}

func pushRedisIDs(t *testing.T, server *miniredis.Miniredis, queue string, ids ...string) {
	t.Helper()
	conn := dialRedis(t, server)
	args := []interface{}{fmt.Sprintf(QueueName, queue)}
	for _, id := range ids {
		args = append(args, id)
	}
	mustRedisCommand(t, conn, "RPUSH", args...)
}

func dialRedis(t *testing.T, server *miniredis.Miniredis) redis.Conn {
	t.Helper()
	return redisTestConn(t, redisTestURL(server))
}

func readyIDs(t *testing.T, server *miniredis.Miniredis, queue string) []string {
	t.Helper()
	key := fmt.Sprintf(QueueName, queue)
	if !server.Exists(key) {
		return nil
	}
	ids, err := server.List(key)
	if err != nil {
		t.Fatal(err)
	}
	return ids
}

func sortedMembers(t *testing.T, server *miniredis.Miniredis, key string) map[string]float64 {
	t.Helper()
	if !server.Exists(key) {
		return nil
	}
	members, err := server.SortedSet(key)
	if err != nil {
		t.Fatal(err)
	}
	return members
}

func scoresClose(left, right map[string]float64) bool {
	if len(left) != len(right) {
		return false
	}
	for id, score := range left {
		other, ok := right[id]
		if !ok || math.Abs(score-other) > 2 {
			return false
		}
	}
	return true
}
