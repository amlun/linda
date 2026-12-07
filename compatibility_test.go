package linda

import (
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	miniredisserver "github.com/alicebob/miniredis/v2/server"
)

// Existing applications may embed RedisSaver for connection/lifecycle methods
// while overriding Get/Put for encryption, auditing or another persistence layer.
// Newly promoted context methods must not bypass those legacy overrides during
// worker execution.
type legacyEmbeddedRedisSaver struct {
	*RedisSaver
	stored   *runtimeFakeSaver
	getCalls int
}

func (s *legacyEmbeddedRedisSaver) Get(id string) (*Job, error) {
	s.getCalls++
	return s.stored.Get(id)
}
func (s *legacyEmbeddedRedisSaver) Put(job *Job) error { return s.stored.Put(job) }

var _ ContextSaver = (*legacyEmbeddedRedisSaver)(nil)

func TestWorkerPreservesEmbeddedRedisSaverOverrides(t *testing.T) {
	for _, mode := range []string{"legacy-broker", "lease-broker"} {
		t.Run(mode, func(t *testing.T) {
			job := &Job{ID: "job", Queue: "jobs", Payload: Payload{Class: t.Name()}}
			handled := 0
			RegisterWorkers(job.Payload.Class, func(...interface{}) error { handled++; return nil })
			stored := newRuntimeSaver(nil, job)
			// The embedded RedisSaver is intentionally disconnected: the
			// application's overrides own storage, as they did before context
			// methods were added to RedisSaver.
			saver := &legacyEmbeddedRedisSaver{RedisSaver: &RedisSaver{}, stored: stored}
			broker := newRuntimeBroker(nil)
			if mode == "lease-broker" {
				leased := &runtimeBackendLeaseBroker{runtimeFakeBroker: broker}
				runReservationWorker(t, leased, saver, runtimeBackendReservation())
				if leased.ackCalls.Load() != 1 || leased.legacyCalls.Load() != 0 {
					t.Fatal("wrapped saver delivery was not acknowledged through its lease")
				}
			} else {
				runRuntimeWorker(t, broker, saver, job.ID)
				if len(broker.deleted) != 1 {
					t.Fatal("wrapped saver delivery was not acknowledged")
				}
			}
			if handled != 1 || saver.getCalls != 1 || stored.putCalls != 1 || stored.saved(job.ID).State.RunTimes != 1 {
				t.Fatalf("legacy saver overrides bypassed: handler=%d get=%d put=%d state=%+v", handled, saver.getCalls, stored.putCalls, stored.saved(job.ID).State)
			}
		})
	}
}

// Embedding *RedisBroker promotes ReserveReady. The poller must keep calling
// the wrapper's Reserve and MigrateExpiredJobs instead.
type legacyEmbeddedRedisBroker struct {
	*RedisBroker
	reserves atomic.Int32
	migrates atomic.Int32
	ready    atomic.Int32
}

func (b *legacyEmbeddedRedisBroker) Reserve(queue string, timeout int64) (string, error) {
	b.reserves.Add(1)
	return b.RedisBroker.Reserve(queue, timeout)
}

func (b *legacyEmbeddedRedisBroker) MigrateExpiredJobs(queue string) {
	b.migrates.Add(1)
	b.RedisBroker.MigrateExpiredJobs(queue)
}

func (b *legacyEmbeddedRedisBroker) ReserveReady(string, int64) (string, error) {
	b.ready.Add(1)
	return "", errors.New("embedded ReserveReady must not replace Reserve")
}

func TestPollerPreservesEmbeddedRedisBrokerOverrides(t *testing.T) {
	server := miniredis.RunT(t)
	inner := &RedisBroker{}
	if err := inner.Connect("redis://"+server.Addr()+"/0", time.Second); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { inner.Close() })
	broker := &legacyEmbeddedRedisBroker{RedisBroker: inner}
	if plan := planBroker(broker); plan.ready != nil || plan.lease != nil || plan.renew != nil {
		t.Fatalf("embedded broker plan = %+v", plan)
	}
	if err := broker.Push("jobs", "job"); err != nil {
		t.Fatal(err)
	}
	quit := make(chan struct{})
	p, err := newPoller(broker, quit)
	if err != nil {
		t.Fatal(err)
	}
	jobs := make(chan Reservation, 1)
	var monitor sync.WaitGroup
	p.pollReservations(jobs, "jobs", 30, time.Hour, &monitor)
	select {
	case got := <-jobs:
		if got.ID != "job" {
			t.Fatalf("reservation = %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for the wrapper Reserve")
	}
	close(quit)
	waitRuntimeMonitor(t, &monitor)
	if broker.ready.Load() != 0 || broker.reserves.Load() == 0 || broker.migrates.Load() == 0 {
		t.Fatalf("ready=%d reserve=%d migrate=%d", broker.ready.Load(), broker.reserves.Load(), broker.migrates.Load())
	}
}

func TestPollerUsesReserveReadyForConcreteRedisBroker(t *testing.T) {
	server := miniredis.RunT(t)
	broker := &RedisBroker{}
	if err := broker.Connect("redis://"+server.Addr()+"/0", time.Second); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { broker.Close() })
	if planBroker(broker).ready == nil {
		t.Fatal("concrete Redis broker did not select ReserveReady")
	}
	if err := broker.Push("jobs", "warm"); err != nil {
		t.Fatal(err)
	}
	if id, err := broker.ReserveReady("jobs", 30); err != nil || id != "warm" {
		t.Fatalf("warm ReserveReady = %q, %v", id, err)
	}
	if err := broker.Delete("jobs", "warm"); err != nil {
		t.Fatal(err)
	}
	if err := broker.Push("jobs", "job"); err != nil {
		t.Fatal(err)
	}
	commands := recordMiniRedisCommands(server)
	before := len(commands())
	quit := make(chan struct{})
	p, err := newPoller(broker, quit)
	if err != nil {
		t.Fatal(err)
	}
	jobs := make(chan Reservation, 1)
	var monitor sync.WaitGroup
	p.pollReservations(jobs, "jobs", 30, time.Hour, &monitor)
	select {
	case got := <-jobs:
		if got.ID != "job" {
			t.Fatalf("reservation = %+v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for ReserveReady")
	}
	close(quit)
	waitRuntimeMonitor(t, &monitor)
	var scripts []string
	for _, command := range commands()[before:] {
		if command == "EVAL" || command == "EVALSHA" {
			scripts = append(scripts, command)
		}
	}
	if len(scripts) == 0 || len(scripts) > 2 {
		t.Fatalf("poll script commands = %v; want one warm ReserveReady call", scripts)
	}
	for _, command := range scripts {
		if command != "EVALSHA" {
			t.Fatalf("poll script commands = %v; want only EVALSHA", scripts)
		}
	}
}

type embeddedPostgresBroker struct {
	*PostgresBroker
}

func TestInitRejectsPromotedLeaseRenewal(t *testing.T) {
	Close()
	t.Cleanup(Close)
	broker := &embeddedPostgresBroker{PostgresBroker: &PostgresBroker{}}
	if plan := planBroker(broker); plan.renew != nil || plan.lease != nil {
		t.Fatalf("embedded PostgreSQL plan = %+v", plan)
	}
	config := runtimeTestConfig()
	config.LeaseRenew = time.Second
	if err := Init(config, broker, newRuntimeSaver(nil)); err == nil || !strings.Contains(err.Error(), "lease renewal") {
		t.Fatalf("Init = %v", err)
	}
	if planBroker(&PostgresBroker{}).renew == nil || planBroker(&RedisBroker{}).ready == nil {
		t.Fatal("concrete drivers lost their built-in capabilities")
	}
}

func recordMiniRedisCommands(server *miniredis.Miniredis) func() []string {
	var mu sync.Mutex
	var commands []string
	server.Server().SetPreHook(func(_ *miniredisserver.Peer, command string, _ ...string) bool {
		mu.Lock()
		commands = append(commands, strings.ToUpper(command))
		mu.Unlock()
		return false
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), commands...)
	}
}
