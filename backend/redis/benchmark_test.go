package redis

import (
	"fmt"
	"github.com/amlun/linda/backend"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/gomodule/redigo/redis"
)

// These benchmarks exercise complete driver workloads. Miniredis includes Go
// server/Lua emulator overhead; LINDA_REDIS_URL adds the same workloads on Redis.
func runRedisBenchmarks(b *testing.B, run func(*testing.B, string, *miniredis.Miniredis)) {
	b.Run("miniredis", func(b *testing.B) {
		server := newRedisTestServer(b)
		run(b, redisTestURL(server), server)
	})
	if rawURL := os.Getenv("LINDA_REDIS_URL"); rawURL != "" {
		b.Run("redis", func(b *testing.B) { run(b, rawURL, nil) })
	}
}

func benchmarkRedisBroker(b *testing.B, rawURL string) (*Broker, string) {
	b.Helper()
	broker := &Broker{}
	if err := broker.Connect(rawURL, time.Second); err != nil {
		b.Fatal(err)
	}
	queue := fmt.Sprintf("linda-benchmark-%d", time.Now().UnixNano())
	b.Cleanup(func() {
		conn, err := broker.connection()
		if err == nil {
			conn.Do("DEL", fmt.Sprintf(QueueName, queue), fmt.Sprintf(ReservedQueueName, queue), fmt.Sprintf(DelayedQueueName, queue))
			conn.Close()
		}
		broker.Close()
	})
	return broker, queue
}

func reportRedisCommandMetric(b *testing.B, server *miniredis.Miniredis, before int) {
	b.Helper()
	if server != nil {
		// Includes Lua's redis.call commands in miniredis, not just round trips.
		b.ReportMetric(float64(server.CommandCount()-before)/float64(b.N), "server-cmd/op")
	}
}

func BenchmarkRedisBrokerPushReserveDelete(b *testing.B) {
	runRedisBenchmarks(b, func(b *testing.B, rawURL string, server *miniredis.Miniredis) {
		broker, queue := benchmarkRedisBroker(b, rawURL)
		workload := func() {
			if err := broker.Push(queue, "job"); err != nil {
				b.Fatal(err)
			}
			if id, err := broker.Reserve(queue, 60); err != nil || id != "job" {
				b.Fatalf("Reserve = %q, %v", id, err)
			}
			if err := broker.Delete(queue, "job"); err != nil {
				b.Fatal(err)
			}
		}
		workload() // Warm the connection pool and script cache.
		before := 0
		if server != nil {
			before = server.CommandCount()
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			workload()
		}
		b.StopTimer()
		reportRedisCommandMetric(b, server, before)
	})
}

func BenchmarkRedisSaverPutGet(b *testing.B) {
	runRedisBenchmarks(b, func(b *testing.B, rawURL string, server *miniredis.Miniredis) {
		saver := &Saver{}
		if err := saver.Connect(rawURL, time.Second); err != nil {
			b.Fatal(err)
		}
		id := fmt.Sprintf("linda-benchmark-saver-%d", time.Now().UnixNano())
		job := &backend.Job{ID: id, Queue: "benchmark", Payload: backend.Payload{Class: "process", Args: []interface{}{strings.Repeat("payload", 32)}}}
		b.Cleanup(func() { saver.Delete(id); saver.Close() })
		workload := func() {
			if err := saver.Put(job); err != nil {
				b.Fatal(err)
			}
			if got, err := saver.Get(id); err != nil || got.ID != id || got.Payload.Class != job.Payload.Class {
				b.Fatalf("Get = %#v, %v", got, err)
			}
		}
		workload()
		before := 0
		if server != nil {
			before = server.CommandCount()
		}
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			workload()
		}
		b.StopTimer()
		reportRedisCommandMetric(b, server, before)
	})
}

func BenchmarkRedisPollCycle(b *testing.B) {
	runRedisBenchmarks(b, func(b *testing.B, rawURL string, server *miniredis.Miniredis) {
		broker, queue := benchmarkRedisBroker(b, rawURL)
		// A future ID keeps the delayed sorted set present without becoming ready.
		if err := broker.Later(queue, "future", 3600); err != nil {
			b.Fatal(err)
		}
		separate := func(b *testing.B) {
			b.Helper()
			if err := broker.Push(queue, "job"); err != nil {
				b.Fatal(err)
			}
			broker.MigrateExpiredJobs(queue)
			if id, err := broker.Reserve(queue, 60); err != nil || id != "job" {
				b.Fatalf("Reserve = %q, %v", id, err)
			}
			if err := broker.Delete(queue, "job"); err != nil {
				b.Fatal(err)
			}
		}
		combined := func(b *testing.B) {
			b.Helper()
			if err := broker.Push(queue, "job"); err != nil {
				b.Fatal(err)
			}
			if id, err := broker.ReserveReady(queue, 60); err != nil || id != "job" {
				b.Fatalf("ReserveReady = %q, %v", id, err)
			}
			if err := broker.Delete(queue, "job"); err != nil {
				b.Fatal(err)
			}
		}
		for _, tc := range []struct {
			name string
			run  func(*testing.B)
		}{
			{"separate", separate},
			{"combined", combined},
		} {
			b.Run(tc.name, func(b *testing.B) {
				tc.run(b) // Warm the pool and script cache.
				before := 0
				if server != nil {
					before = server.CommandCount()
				}
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					tc.run(b)
				}
				b.StopTimer()
				reportRedisCommandMetric(b, server, before)
			})
		}
	})
}

func BenchmarkRedisMigrationBatch(b *testing.B) {
	for _, backlog := range []int{100, 10000} {
		b.Run(fmt.Sprintf("backlog=%d", backlog), func(b *testing.B) {
			runRedisBenchmarks(b, func(b *testing.B, rawURL string, _ *miniredis.Miniredis) {
				broker, queue := benchmarkRedisBroker(b, rawURL)
				conn := redisTestConn(b, rawURL)
				source, ready := fmt.Sprintf(DelayedQueueName, queue), fmt.Sprintf(QueueName, queue)
				expired := time.Now().Unix() - 1
				for start := 0; start < backlog; start += 1000 {
					end := start + 1000
					if end > backlog {
						end = backlog
					}
					args := []interface{}{source}
					for i := start; i < end; i++ {
						args = append(args, expired, fmt.Sprintf("job-%06d", i))
					}
					mustRedisCommand(b, conn, "ZADD", args...)
				}
				restore := []interface{}{source}
				for i := 0; i < redisMigrationBatchSize; i++ {
					restore = append(restore, expired, fmt.Sprintf("job-%06d", i))
				}
				broker.MigrateExpiredJobs(queue) // Warm the script cache.
				mustRedisCommand(b, conn, "DEL", ready)
				mustRedisCommand(b, conn, "ZADD", restore...)
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					broker.MigrateExpiredJobs(queue)
					b.StopTimer()
					moved, err := redis.Int(conn.Do("LLEN", ready))
					if err != nil || moved != redisMigrationBatchSize {
						b.Fatalf("migration moved %d, %v; want %d", moved, err, redisMigrationBatchSize)
					}
					mustRedisCommand(b, conn, "DEL", ready)
					mustRedisCommand(b, conn, "ZADD", restore...)
					b.StartTimer()
				}
				b.StopTimer()
				b.ReportMetric(redisMigrationBatchSize, "jobs/op")
			})
		})
	}
}
