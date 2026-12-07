package postgres

import (
	"context"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/amlun/linda/backend"
)

func unitJob() *backend.Job {
	return &backend.Job{ID: "job", Queue: "queue", Retry: 3,
		CreatedAt: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC),
		Payload:   backend.Payload{Class: "handler", Args: []interface{}{"hello", float64(42)}}}
}

func TestConfiguration(t *testing.T) {
	cfg, err := parseConfiguration("postgresql://user:secret@localhost:5432/jobs?schema=tenant%22one&timeout=25&application_name=linda-test&sslmode=disable&pool_max_conns=7", 0)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.schema != "tenant\"one" || cfg.timeout != 25*time.Millisecond || cfg.pool.MaxConns != 7 {
		t.Fatalf("configuration = %+v", cfg)
	}
	if got := cfg.pool.ConnConfig.RuntimeParams["application_name"]; got != "linda-test" {
		t.Fatalf("application_name = %q", got)
	}
	for _, key := range []string{"schema", "timeout"} {
		if _, ok := cfg.pool.ConnConfig.RuntimeParams[key]; ok {
			t.Fatalf("Linda-only %s was forwarded to PostgreSQL", key)
		}
	}
	if cfg.pool.ConnConfig.ConnectTimeout != cfg.timeout {
		t.Fatalf("connect timeout = %s, want %s", cfg.pool.ConnConfig.ConnectTimeout, cfg.timeout)
	}
	cfg, err = parseConfiguration("postgres://localhost/db", 2*time.Second)
	if err != nil || cfg.schema != "public" || cfg.timeout != 2*time.Second {
		t.Fatalf("override configuration = %+v, %v", cfg, err)
	}
	cfg, err = parseConfiguration("postgres://localhost/db", 0)
	if err != nil || cfg.timeout != time.Second {
		t.Fatalf("default configuration = %+v, %v", cfg, err)
	}
}

func TestConfigurationPreservesPostgresSettings(t *testing.T) {
	for _, tc := range []struct {
		name   string
		query  string
		params map[string]string
		tls    bool
	}{
		{name: "encoded spaces and literal plus", query: "application_name=linda%20worker+dispatch%2Btest&default_transaction_isolation=repeatable%20read&sslmode=disable", params: map[string]string{
			"application_name":              "linda worker+dispatch+test",
			"default_transaction_isolation": "repeatable read",
		}},
		{name: "startup options", query: "options=-c%20search_path%3Dtenant,public&sslmode=disable", params: map[string]string{"options": "-c search_path=tenant,public"}},
		{name: "literal semicolon", query: "application_name=linda;worker&sslmode=disable", params: map[string]string{"application_name": "linda;worker"}},
		{name: "repeated setting", query: "application_name=first&application_name=second%20worker&sslmode=disable", params: map[string]string{"application_name": "second worker"}},
		{name: "TLS alias follows sslmode", query: "sslmode=disable&ssl=true", tls: true},
		{name: "sslmode follows TLS alias", query: "ssl=true&sslmode=disable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := parseConfiguration("postgres://localhost/jobs?timeout=2000&"+tc.query+"&schema=tenant%22one", 0)
			if err != nil {
				t.Fatal(err)
			}
			if cfg.schema != "tenant\"one" || cfg.timeout != 2*time.Second {
				t.Fatalf("Linda options = schema %q, timeout %s", cfg.schema, cfg.timeout)
			}
			for key, want := range tc.params {
				if got := cfg.pool.ConnConfig.RuntimeParams[key]; got != want {
					t.Errorf("PostgreSQL setting %s = %q, want %q", key, got, want)
				}
			}
			if got := cfg.pool.ConnConfig.TLSConfig != nil; got != tc.tls {
				t.Errorf("TLS enabled = %v, want %v", got, tc.tls)
			}
			for _, key := range []string{"schema", "timeout"} {
				if _, ok := cfg.pool.ConnConfig.RuntimeParams[key]; ok {
					t.Errorf("Linda-only %s was forwarded to PostgreSQL", key)
				}
			}
		})
	}
}

func TestInvalidConfiguration(t *testing.T) {
	for _, rawURL := range []string{
		"", "://invalid", "redis://localhost", "postgres:localhost/db", "postgres://localhost/db#fragment",
		"postgres://localhost/db?timeout=", "postgres://localhost/db?timeout=0", "postgres://localhost/db?timeout=-1",
		"postgres://localhost/db?timeout=no", "postgres://localhost/db?timeout=9223372036854775807",
		"postgres://localhost/db?timeout=1&timeout=2", "postgres://localhost/db?timeout=%zz",
		"postgres://localhost/db?schema=", "postgres://localhost/db?schema=a&schema=b",
		"postgres://localhost/db?schema=%00", "postgres://localhost/db?schema=%ff",
		"postgres://localhost/db?schema=" + strings.Repeat("x", 64),
		"postgres://localhost/db?schema=" + strings.Repeat("界", 22),
		"postgres://localhost/db?pool_max_conns=zero",
		"postgres://localhost/db?application_name", "postgres://localhost/db?application_name=extra=separator",
		"postgres://localhost/db?application_name=%zz", "postgres://localhost/db?application_name=%00",
		"postgres://localhost/db?sch%65ma=a&schema=b", "postgres://localhost/db?time%6fut=1&timeout=2",
	} {
		t.Run(rawURL, func(t *testing.T) {
			if _, err := parseConfiguration(rawURL, 0); err == nil {
				t.Fatal("invalid configuration accepted")
			}
		})
	}
}

func TestValidation(t *testing.T) {
	for _, delay := range []int64{-1, math.MaxInt64, maxDelaySeconds + 1} {
		if err := validateDelay(delay); err == nil {
			t.Fatalf("accepted invalid delay %d", delay)
		}
	}
	for _, delay := range []int64{0, 1, maxDelaySeconds} {
		if err := validateDelay(delay); err != nil {
			t.Fatalf("valid delay %d: %v", delay, err)
		}
	}
	for _, value := range []string{"", "bad\xff", "bad\x00"} {
		if err := validateText(value, "field"); err == nil {
			t.Errorf("accepted routing field %q", value)
		}
	}
	for _, value := range []string{"任务-📨-\uFFFD", "with spaces", "quote'\";"} {
		if err := validateText(value, "field"); err != nil {
			t.Errorf("valid routing field %q: %v", value, err)
		}
	}
	for _, completion := range []backend.Completion{{Delay: 1}, {Reschedule: true, Delay: -1}} {
		if err := validateCompletion(completion); err == nil {
			t.Errorf("accepted completion %+v", completion)
		}
	}
	for _, completion := range []backend.Completion{{}, {Reschedule: true}, {Reschedule: true, Delay: 3}} {
		if err := validateCompletion(completion); err != nil {
			t.Errorf("valid completion %+v: %v", completion, err)
		}
	}
	if _, err := encodeJob(nil); err == nil {
		t.Fatal("nil job accepted")
	}
	for _, change := range []func(*backend.Job){
		func(j *backend.Job) { j.ID = "" },
		func(j *backend.Job) { j.Queue = "" },
		func(j *backend.Job) { j.ID = "\xff" },
		func(j *backend.Job) { j.Queue = "\x00" },
		func(j *backend.Job) { j.Period = -1 },
		func(j *backend.Job) { j.Period = maxDelaySeconds + 1 },
		func(j *backend.Job) { j.Retry = -1 },
		func(j *backend.Job) { j.Payload.Args = []interface{}{func() {}} },
		func(j *backend.Job) { j.Payload.Args = []interface{}{math.NaN()} },
		func(j *backend.Job) { j.CreatedAt = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC) },
	} {
		job := unitJob()
		change(job)
		if _, err := encodeJob(job); err == nil {
			t.Errorf("accepted invalid job %+v", job)
		}
	}
	job := unitJob()
	job.Payload.Args = []interface{}{"payload\x00is valid JSON"}
	if _, err := encodeJob(job); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidPeriodOverflow(t *testing.T) {
	job := unitJob()
	job.Period = maxDelaySeconds + 1
	for _, call := range []func() error{
		func() error { return (&Saver{}).Put(job) },
		func() error { return (&Store{}).Enqueue(context.Background(), job, 0) },
		func() error {
			return (&Store{}).Finish(context.Background(), backend.Reservation{ID: job.ID, Queue: job.Queue, Token: "token"}, job, backend.Completion{})
		},
	} {
		if err := call(); err == nil || errors.Is(err, backend.ErrNotConnected) || !strings.Contains(err.Error(), "period") {
			t.Fatalf("period overflow reached storage: %v", err)
		}
	}
	job.Period, job.Retry = maxDelaySeconds, math.MaxInt64
	if _, err := encodeJob(job); err != nil {
		t.Fatalf("valid interval boundary or large retry limit rejected: %v", err)
	}
}

func TestLeaseTokens(t *testing.T) {
	seen := make(map[string]bool)
	for i := 0; i < 100; i++ {
		token, err := newToken()
		if err != nil || len(token) != 64 || seen[token] {
			t.Fatalf("token = %q, %v", token, err)
		}
		seen[token] = true
	}
}

func TestDisconnectedAndNilLifecycle(t *testing.T) {
	ctx := context.Background()
	reservation := backend.Reservation{ID: "job", Queue: "queue", Token: "token"}
	for _, b := range []*Broker{nil, {}} {
		for i := 0; i < 2; i++ {
			if err := b.Close(); err != nil {
				t.Fatal(err)
			}
			b.MigrateExpiredJobs("queue")
		}
		for _, call := range []func() error{
			func() error { return b.Migrate(ctx) },
			func() error { _, err := b.Reserve("queue", 0); return err },
			func() error { _, err := b.Reserve("queue", 1); return err },
			func() error { return b.Push("queue", "job") },
			func() error { return b.Later("queue", "job", 1) },
			func() error { return b.Delete("queue", "job") },
			func() error { return b.Release("queue", "job", 1) },
			func() error { return b.AckLease(ctx, reservation) },
			func() error { return b.ReleaseLease(ctx, reservation, 1) },
		} {
			if err := call(); !errors.Is(err, backend.ErrNotConnected) {
				t.Fatalf("disconnected broker: %v", err)
			}
		}
		if b.AtomicWith(&Saver{}) != nil {
			t.Fatal("disconnected broker has atomic coordinator")
		}
	}
	var nilBroker *Broker
	if err := nilBroker.Connect("postgres://localhost", time.Second); !errors.Is(err, backend.ErrNotConnected) {
		t.Fatal(err)
	}
	for _, s := range []*Saver{nil, {}} {
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		for _, call := range []func() error{
			func() error { return s.Migrate(ctx) },
			func() error { return s.Put(unitJob()) },
			func() error { _, err := s.Get("job"); return err },
			func() error { return s.Delete("job") },
		} {
			if err := call(); !errors.Is(err, backend.ErrNotConnected) {
				t.Fatalf("disconnected saver: %v", err)
			}
		}
	}
	var nilSaver *Saver
	if err := nilSaver.Connect("postgres://localhost", time.Second); !errors.Is(err, backend.ErrNotConnected) {
		t.Fatal(err)
	}
	for _, s := range []*Store{nil, {}} {
		if err := s.Close(); err != nil {
			t.Fatal(err)
		}
		if err := s.Migrate(ctx); !errors.Is(err, backend.ErrNotConnected) {
			t.Fatal(err)
		}
		if err := s.Enqueue(ctx, unitJob(), 0); !errors.Is(err, backend.ErrNotConnected) {
			t.Fatal(err)
		}
		if err := s.Finish(ctx, reservation, unitJob(), backend.Completion{}); !errors.Is(err, backend.ErrNotConnected) {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(s.Broker().connection(), (*resource)(nil)) || s.Saver().connection() != nil {
			t.Fatal("nil store returned connected view")
		}
	}
	if _, err := Open(nil, "postgres://localhost"); err == nil {
		t.Fatal("nil context accepted")
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Open(ctx, "postgres://127.0.0.1:1/db?sslmode=disable"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Open canceled = %v", err)
	}
}
