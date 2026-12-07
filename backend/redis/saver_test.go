package redis

import (
	"errors"
	"fmt"
	"github.com/amlun/linda/backend"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gomodule/redigo/redis"
)

func redisTestJob() *backend.Job {
	return &backend.Job{
		ID:        "job-1",
		Queue:     "emails",
		Period:    60,
		Retry:     3,
		CreatedAt: time.Date(2025, time.January, 2, 3, 4, 5, 0, time.UTC),
		Payload: backend.Payload{
			Class: "send-email",
			Args:  []interface{}{"hello", float64(42), true, map[string]interface{}{"recipient": "user@example.test"}},
		},
		State: backend.State{RunTimes: 2, LastRunAt: time.Date(2025, time.January, 2, 4, 0, 0, 0, time.UTC), Retries: 1},
	}
}

func TestRedisSaverCRUD(t *testing.T) {
	saver, server := newRedisTestSaver(t)
	job := redisTestJob()
	if _, err := saver.Get(job.ID); !errors.Is(err, redis.ErrNil) {
		t.Fatalf("missing Get = %v; want redis.ErrNil", err)
	}
	if err := saver.Put(job); err != nil {
		t.Fatal(err)
	}
	if !server.Exists(fmt.Sprintf(JobInfoPrefix, job.ID)) {
		t.Fatal("job was not written using the existing key format")
	}
	got, err := saver.Get(job.ID)
	if err != nil || !reflect.DeepEqual(got, job) {
		t.Fatalf("Get = %#v, %v; want %#v", got, err, job)
	}
	job.State.RunTimes++
	job.Payload.Args = []interface{}{"updated"}
	if err := saver.Put(job); err != nil {
		t.Fatal(err)
	}
	got, err = saver.Get(job.ID)
	if err != nil || !reflect.DeepEqual(got, job) {
		t.Fatalf("updated Get = %#v, %v; want %#v", got, err, job)
	}
	for i := 0; i < 2; i++ {
		if err := saver.Delete(job.ID); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := saver.Get(job.ID); got != nil || !errors.Is(err, redis.ErrNil) {
		t.Fatalf("deleted Get = %#v, %v; want nil, redis.ErrNil", got, err)
	}
}

func TestRedisSaverUnicodeRoutingFieldsRoundTrip(t *testing.T) {
	saver, _ := newRedisTestSaver(t)
	job := redisTestJob()
	job.ID, job.Queue = "任务-📨-\uFFFD", "邮件-📬-\uFFFD"
	if err := saver.Put(job); err != nil {
		t.Fatal(err)
	}
	got, err := saver.Get(job.ID)
	if err != nil || !reflect.DeepEqual(got, job) {
		t.Fatalf("Unicode routing fields changed: got %#v, %v; want %#v", got, err, job)
	}
}

func TestRedisSaverCloseAndUnconnected(t *testing.T) {
	for _, saver := range []*Saver{nil, {}} {
		for i := 0; i < 2; i++ {
			if err := saver.Close(); err != nil {
				t.Fatal(err)
			}
		}
		for _, call := range []func() error{
			func() error { return saver.Put(redisTestJob()) },
			func() error { _, err := saver.Get("id"); return err },
			func() error { return saver.Delete("id") },
		} {
			if err := call(); !errors.Is(err, errRedisNotConnected) {
				t.Fatalf("unconnected operation = %v; want not-connected error", err)
			}
		}
	}
	var saver *Saver
	if err := saver.Connect("redis://localhost", time.Second); err == nil {
		t.Fatal("nil saver Connect succeeded")
	}
	connected, _ := newRedisTestSaver(t)
	if err := connected.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := connected.Get("id"); !errors.Is(err, errRedisNotConnected) {
		t.Fatalf("Get after Close = %v", err)
	}
}

func TestRedisSaverInvalidJobs(t *testing.T) {
	saver, server := newRedisTestSaver(t)
	for _, tc := range []struct {
		name string
		job  *backend.Job
	}{
		{"nil", nil},
		{"empty_id", &backend.Job{Queue: "queue"}},
		{"empty_queue", &backend.Job{ID: "id"}},
		{"invalid_utf8_id", &backend.Job{ID: "id-\xff", Queue: "queue"}},
		{"invalid_utf8_queue", &backend.Job{ID: "id", Queue: "queue-\xff"}},
		{"negative_period", &backend.Job{ID: "id", Queue: "queue", Period: -1}},
		{"negative_retry", &backend.Job{ID: "id", Queue: "queue", Retry: -1}},
		{"unsupported_argument", &backend.Job{ID: "id", Queue: "queue", Payload: backend.Payload{Args: []interface{}{func() {}}}}},
		{"invalid_number", &backend.Job{ID: "id", Queue: "queue", Payload: backend.Payload{Args: []interface{}{math.NaN()}}}},
		{"invalid_time", &backend.Job{ID: "id", Queue: "queue", CreatedAt: time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := server.CommandCount()
			if err := saver.Put(tc.job); err == nil {
				t.Fatal("invalid job was accepted")
			}
			if got := server.CommandCount() - before; got != 0 {
				t.Fatalf("invalid job reached Redis: %d commands", got)
			}
		})
	}
	before := server.CommandCount()
	if _, err := saver.Get(""); err == nil {
		t.Fatal("empty Get ID was accepted")
	}
	if err := saver.Delete(""); err == nil {
		t.Fatal("empty Delete ID was accepted")
	}
	if got := server.CommandCount() - before; got != 0 {
		t.Fatalf("empty IDs reached Redis: %d commands", got)
	}
}

func TestRedisSaverMalformedRecords(t *testing.T) {
	saver, server := newRedisTestSaver(t)
	for _, tc := range []struct{ name, data string }{
		{"null", `null`},
		{"empty", ``},
		{"empty_object", `{}`},
		{"truncated", `{"id":`},
		{"array", `[]`},
		{"missing_id", `{"queue":"queue"}`},
		{"empty_queue", `{"id":"record","queue":""}`},
		{"mismatched_id", `{"id":"another","queue":"queue"}`},
		{"negative_period", `{"id":"record","queue":"queue","period":-1}`},
		{"negative_retry", `{"id":"record","queue":"queue","retry":-1}`},
		{"bad_field_type", `{"id":"record","queue":"queue","retry":"three"}`},
		{"bad_timestamp", `{"id":"record","queue":"queue","created_at":"oops"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := server.Set(fmt.Sprintf(JobInfoPrefix, "record"), tc.data); err != nil {
				t.Fatal(err)
			}
			if job, err := saver.Get("record"); err == nil || job != nil {
				t.Fatalf("Get malformed record = %#v, %v; want nil, error", job, err)
			}
		})
	}
}

func TestRedisSaverBackendErrors(t *testing.T) {
	saver, server := newRedisTestSaver(t)
	conn := redisTestConn(t, redisTestURL(server))
	mustRedisCommand(t, conn, "RPUSH", fmt.Sprintf(JobInfoPrefix, "wrong-type"), "value")
	if _, err := saver.Get("wrong-type"); err == nil || !strings.Contains(err.Error(), "WRONGTYPE") {
		t.Fatalf("Get wrong type = %v", err)
	}
	server.SetError("ERR injected saver error")
	for _, call := range []func() error{
		func() error { return saver.Put(redisTestJob()) },
		func() error { _, err := saver.Get("id"); return err },
		func() error { return saver.Delete("id") },
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), "injected saver error") {
			t.Fatalf("operation did not return backend error: %v", err)
		}
	}
}

func TestRedisSaverNoPingOnHotCheckout(t *testing.T) {
	saver, server := newRedisTestSaver(t)
	before := server.CommandCount()
	if err := saver.Put(redisTestJob()); err != nil {
		t.Fatal(err)
	}
	if _, err := saver.Get(redisTestJob().ID); err != nil {
		t.Fatal(err)
	}
	if err := saver.Delete(redisTestJob().ID); err != nil {
		t.Fatal(err)
	}
	if got := server.CommandCount() - before; got != 3 {
		t.Fatalf("Put/Get/Delete issued %d commands; want three and no PING", got)
	}
}
