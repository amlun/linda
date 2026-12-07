package linda

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/jackc/pgx/v5"
)

// These tests create and drop only an unpredictable dedicated schema. They never
// modify the configured deployment's Linda tables or shared public namespace.
func newPostgresIntegrationStore(t *testing.T) (*PostgresStore, string) {
	t.Helper()
	rawURL := os.Getenv("LINDA_POSTGRES_URL")
	if rawURL == "" {
		t.Skip("set LINDA_POSTGRES_URL to test against PostgreSQL")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Del("timeout")
	q.Del("schema")
	u.RawQuery = q.Encode()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("linda_runtime_%d", time.Now().UnixNano())
	if !strings.HasPrefix(schema, "linda_runtime_") {
		t.Fatal("unexpected test schema")
	}
	quoted := pgx.Identifier{schema}.Sanitize()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+quoted); err != nil {
		admin.Close(context.Background())
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cleanupCancel()
		if _, err := admin.Exec(cleanupCtx, "DROP SCHEMA "+quoted+" CASCADE"); err != nil {
			t.Error(err)
		}
		if err := admin.Close(cleanupCtx); err != nil {
			t.Error(err)
		}
	})
	q.Set("schema", schema)
	q.Set("timeout", "5000")
	u.RawQuery = q.Encode()
	store, err := NewPostgres(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	return store, u.String()
}

func TestPostgresIntegrationFactories(t *testing.T) {
	_, rawURL := newPostgresIntegrationStore(t)
	for _, scheme := range []string{"postgres", "postgresql"} {
		t.Run(scheme, func(t *testing.T) {
			u, _ := url.Parse(rawURL)
			u.Scheme = scheme
			// The root factory's timeout parser must leave ordinary PostgreSQL
			// URI syntax for the driver, including spaces, plus and semicolons.
			u.RawQuery += "&application_name=factory%20worker+dispatch;test&options=-c%20statement_timeout%3D4000"
			b, err := NewBroker(u.String())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { b.Close() })
			s, err := NewSaver(u.String())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { s.Close() })
			if _, ok := b.(*PostgresBroker); !ok {
				t.Fatalf("broker type = %T", b)
			}
			if _, ok := s.(*PostgresSaver); !ok {
				t.Fatalf("saver type = %T", s)
			}
			if b.(AtomicBroker).AtomicWith(s) != nil {
				t.Fatal("independent factory pools incorrectly share a transaction")
			}
			job := &Job{ID: scheme, Queue: "factories", Retry: 3}
			if err := Enqueue(context.Background(), b, s, job, 0); err != nil {
				t.Fatal(err)
			}
			r, err := b.(LeaseBroker).ReserveLease(context.Background(), job.Queue, 60)
			if err != nil || r.ID != job.ID || r.Token == "" {
				t.Fatalf("factory reservation = %+v, %v", r, err)
			}
			if err := b.(LeaseBroker).AckLease(context.Background(), r); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestPostgresIntegrationRuntime(t *testing.T) {
	for _, tc := range []struct{ mode, suffix string }{
		{"shared-postgres", ""},
		{"postgres-broker-redis-saver", ""},
		{"redis-broker-postgres-saver", ""},
		{"shared-postgres", ":reserved"},
		{"shared-postgres", ":delayed"},
		{"postgres-broker-redis-saver", ":reserved"},
		{"postgres-broker-redis-saver", ":delayed"},
	} {
		t.Run(tc.mode+tc.suffix, func(t *testing.T) {
			mode := tc.mode
			store, _ := newPostgresIntegrationStore(t)
			var b Broker = store.Broker()
			var s Saver = store.Saver()
			var redisURL string
			if mode != "shared-postgres" {
				server := miniredis.RunT(t)
				redisURL = "redis://" + server.Addr()
				var err error
				if mode == "postgres-broker-redis-saver" {
					s, err = NewSaver(redisURL)
				} else {
					b, err = NewBroker(redisURL)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { b.Close(); s.Close() })
			if mode == "shared-postgres" && b.(AtomicBroker).AtomicWith(s) == nil {
				t.Fatal("shared views did not select transactional storage")
			}
			queue := fmt.Sprintf("runtime-%d", time.Now().UnixNano()) + tc.suffix
			job := &Job{
				ID: queue + "-job", Queue: queue, Retry: 3, CreatedAt: time.Now(),
				Payload: Payload{Class: queue, Args: []interface{}{"hello", float64(42)}},
			}
			calls := 0
			RegisterWorkers(queue, func(args ...interface{}) error {
				calls++
				if !reflect.DeepEqual(args, job.Payload.Args) {
					t.Errorf("handler args = %v; want %v", args, job.Payload.Args)
				}
				Quit()
				return nil
			})
			if err := Enqueue(context.Background(), b, s, job, 0); err != nil {
				t.Fatal(err)
			}
			Close()
			if err := Init(Config{Queue: queue, Timeout: 60, Interval: time.Millisecond, PollerNum: 2, WorkerNum: 2}, b, s); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(Close)
			result := make(chan error, 1)
			go func() { result <- Run() }()
			select {
			case err := <-result:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(10 * time.Second):
				Quit()
				t.Fatal("PostgreSQL worker did not stop")
			}
			if calls != 1 {
				t.Fatalf("handler calls = %d; want 1", calls)
			}
			var inspector Saver = store.Saver()
			if mode == "postgres-broker-redis-saver" {
				var err error
				inspector, err = NewSaver(redisURL)
				if err != nil {
					t.Fatal(err)
				}
			}
			t.Cleanup(func() { inspector.Close() })
			completed, err := inspector.Get(job.ID)
			if err != nil || completed == nil || completed.State.RunTimes != 1 || completed.State.Retries != 0 {
				t.Fatalf("completed state = %+v, %v", completed, err)
			}
			if mode != "redis-broker-postgres-saver" {
				probe := store.Broker()
				defer probe.Close()
				if id, err := probe.Reserve(queue, 0); err != nil || id != "" {
					t.Fatalf("completed task still queued: %q, %v", id, err)
				}
			}
		})
	}
}
