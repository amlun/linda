package postgres

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/amlun/linda/backend"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var schemaCounter atomic.Uint64

type testDatabase struct {
	store  *Store
	admin  *pgxpool.Pool
	url    string
	schema string
}

// Every integration test creates and drops only its own uniquely named schema.
// The configured database and other schemas are never reset or truncated.
func newTestDatabase(t *testing.T, migrate bool, suffix string) *testDatabase {
	t.Helper()
	rawURL := os.Getenv("LINDA_POSTGRES_URL")
	if rawURL == "" {
		t.Skip("set LINDA_POSTGRES_URL to run real PostgreSQL tests")
	}
	cfg, err := parseConfiguration(rawURL, 0)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	admin, err := pgxpool.NewWithConfig(ctx, cfg.pool)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("linda_test_%x_%x%s", time.Now().UnixNano(), schemaCounter.Add(1), suffix)
	if _, err := admin.Exec(ctx, `CREATE SCHEMA `+pgx.Identifier{schema}.Sanitize()); err != nil {
		admin.Close()
		t.Fatal(err)
	}
	db := &testDatabase{admin: admin, schema: schema}
	t.Cleanup(func() {
		_ = db.store.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.Exec(ctx, `DROP SCHEMA IF EXISTS `+pgx.Identifier{schema}.Sanitize()+` CASCADE`); err != nil {
			t.Errorf("drop test schema: %v", err)
		}
		admin.Close()
	})
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	query := u.Query()
	query.Set("schema", schema)
	query.Set("timeout", "5000")
	query.Set("application_name", schema)
	u.RawQuery = query.Encode()
	db.url = u.String()
	db.store, err = Open(ctx, db.url)
	if err != nil {
		t.Fatal(err)
	}
	if migrate {
		if err := db.store.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func (db *testDatabase) exec(t *testing.T, sql string, arguments ...interface{}) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := db.admin.Exec(ctx, sql, arguments...); err != nil {
		t.Fatal(err)
	}
}

func (db *testDatabase) count(t *testing.T, table string) int {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var count int
	if err := db.admin.QueryRow(ctx, `SELECT count(*) FROM `+pgx.Identifier{db.schema, table}.Sanitize()).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func requireLease(t *testing.T, b *Broker, queue string, timeout int64) backend.Reservation {
	t.Helper()
	lease, err := b.ReserveLease(context.Background(), queue, timeout)
	if err != nil || lease.ID == "" || lease.Token == "" || lease.Queue != queue || lease.ExpiresAt.IsZero() {
		t.Fatalf("ReserveLease = %+v, %v", lease, err)
	}
	return lease
}

func requireNoJob(t *testing.T, b *Broker, queue string) {
	t.Helper()
	lease, err := b.ReserveLease(context.Background(), queue, 60)
	if err != nil || lease != (backend.Reservation{}) {
		t.Fatalf("empty ReserveLease = %+v, %v", lease, err)
	}
}

func TestPostgresMigrationExplicitAndConcurrent(t *testing.T) {
	// Quotes, spaces and punctuation exercise safe identifier quoting, even when
	// the caller changes search_path to another schema.
	db := newTestDatabase(t, false, ` odd";--`)
	ctx := context.Background()
	if err := db.store.Saver().Put(unitJob()); err == nil {
		t.Fatal("Open unexpectedly created tables")
	}
	var callers sync.WaitGroup
	for i := 0; i < 8; i++ {
		callers.Go(func() {
			if err := db.store.Migrate(ctx); err != nil {
				t.Error(err)
			}
		})
	}
	callers.Wait()
	if t.Failed() {
		return
	}
	if err := db.store.Saver().Put(unitJob()); err != nil {
		t.Fatal(err)
	}
	if err := db.store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if db.count(t, "linda_jobs") != 1 {
		t.Fatal("repeated migration removed existing data")
	}
	// Migrate must not silently create a missing schema.
	db.exec(t, `DROP SCHEMA `+pgx.Identifier{db.schema}.Sanitize()+` CASCADE`)
	if err := db.store.Migrate(ctx); err == nil {
		t.Fatal("Migrate created a missing schema")
	}
}

func TestPostgresSaverRoundTripAndMalformed(t *testing.T) {
	db := newTestDatabase(t, true, "")
	s := db.store.Saver()
	job := unitJob()
	job.ID, job.Queue = "任务-📨-\uFFFD", "邮件-📬"
	job.Payload.Args = []interface{}{"embedded\x00payload", float64(42), true, nil, map[string]interface{}{"key": "value"}}
	if _, err := s.Get(job.ID); !errors.Is(err, backend.ErrJobNotFound) {
		t.Fatalf("missing Get = %v", err)
	}
	if err := s.Put(job); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetContext(context.Background(), job.ID)
	if err != nil || !reflect.DeepEqual(got, job) {
		t.Fatalf("JSON round trip = %#v, %v; want %#v", got, err, job)
	}
	job.State.RunTimes++
	if err := s.PutContext(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	got, err = s.Get(job.ID)
	if err != nil || !reflect.DeepEqual(got, job) || db.count(t, "linda_jobs") != 1 {
		t.Fatalf("upsert = %#v, %v", got, err)
	}
	for i := 0; i < 2; i++ {
		if err := s.DeleteContext(context.Background(), job.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Get(job.ID); !errors.Is(err, backend.ErrJobNotFound) {
		t.Fatalf("deleted Get = %v", err)
	}
	for _, record := range []string{
		`null`, `{}`, `[]`, `1`, `{"id":"other","queue":"queue"}`,
		`{"id":"job","queue":"other"}`, `{"id":"job","queue":"queue","retry":-1}`,
		`{"id":"job","queue":"queue","period":-1}`, `{"id":"job","queue":"queue","retry":"bad"}`,
		fmt.Sprintf(`{"id":"job","queue":"queue","period":%d}`, maxDelaySeconds+1),
		`{"id":"job","queue":"queue","created_at":"not-a-time"}`,
		`{"id":"job","queue":"queue\u0000"}`,
	} {
		db.exec(t, `INSERT INTO `+db.store.resource.jobs+` (id, queue, data) VALUES ('job', 'queue', $1::json)
			ON CONFLICT (id) DO UPDATE SET data = EXCLUDED.data`, record)
		if got, err := s.Get("job"); err == nil || got != nil {
			t.Fatalf("malformed record %s returned %#v, %v", record, got, err)
		}
	}
	before := db.count(t, "linda_jobs")
	for _, invalid := range []*backend.Job{nil, {ID: "bad\xff", Queue: "queue"}, {ID: "bad\x00", Queue: "queue"}, {ID: "job", Queue: "queue\xff"}, {ID: "job", Queue: "queue\x00"}, {ID: "job", Queue: "queue", Retry: -1}} {
		if err := s.Put(invalid); err == nil {
			t.Fatalf("invalid Put accepted: %+v", invalid)
		}
	}
	if db.count(t, "linda_jobs") != before {
		t.Fatal("invalid jobs changed stored data")
	}
}

func TestPostgresBrokerTransitionsAndDuplicates(t *testing.T) {
	db := newTestDatabase(t, true, "")
	b := db.store.Broker()
	ctx := context.Background()
	requireNoJob(t, b, "queue")
	for _, id := range []string{"first", "second"} {
		if err := b.PushContext(ctx, "queue", id); err != nil {
			t.Fatal(err)
		}
	}
	first := requireLease(t, b, "queue", 60)
	if first.ID != "first" {
		t.Fatalf("first claim = %q", first.ID)
	}
	if err := b.Later("queue", first.ID, 0); !errors.Is(err, backend.ErrJobExists) {
		t.Fatalf("duplicate reserved ID = %v", err)
	}
	var token string
	var expiry time.Time
	if err := db.admin.QueryRow(ctx, `SELECT lease_token, available_at FROM `+db.store.resource.queue+` WHERE queue = 'queue' AND id = $1`, first.ID).Scan(&token, &expiry); err != nil || token != first.Token || !expiry.Equal(first.ExpiresAt) {
		t.Fatalf("duplicate changed lease: %q, %v, %v", token, expiry, err)
	}
	second := requireLease(t, b, "queue", 60)
	if second.ID != "second" {
		t.Fatal(second.ID)
	}
	requireNoJob(t, b, "queue")
	if err := b.ReleaseLease(ctx, first, 0); err != nil {
		t.Fatal(err)
	}
	if err := b.AckLease(ctx, first); !errors.Is(err, backend.ErrLeaseLost) {
		t.Fatalf("released token accepted: %v", err)
	}
	firstAgain := requireLease(t, b, "queue", 60)
	if firstAgain.ID != first.ID || firstAgain.Token == first.Token {
		t.Fatalf("reclaim = %+v", firstAgain)
	}
	// ExpiresAt is not trusted; a client cannot extend a lease by changing it.
	firstAgain.ExpiresAt = time.Time{}
	if err := b.AckLease(ctx, firstAgain); err != nil {
		t.Fatal(err)
	}
	if err := b.Delete("queue", second.ID); err != nil {
		t.Fatal(err)
	}
	if err := b.Delete("queue", second.ID); err != nil {
		t.Fatal(err)
	}
	if err := b.Release("queue", "missing", 0); !errors.Is(err, backend.ErrLeaseLost) {
		t.Fatalf("release absent = %v", err)
	}
	if err := b.LaterContext(ctx, "queue", "delayed", 60); err != nil {
		t.Fatal(err)
	}
	if err := b.Push("queue", "delayed"); !errors.Is(err, backend.ErrJobExists) {
		t.Fatalf("duplicate delayed = %v", err)
	}
	requireNoJob(t, b, "queue")
	db.exec(t, `UPDATE `+db.store.resource.queue+` SET available_at = clock_timestamp() - interval '1 second' WHERE id = 'delayed'`)
	b.MigrateExpiredJobs("queue") // Not needed for expiry recovery.
	if id, err := b.Reserve("queue", 0); id != "delayed" || err != nil {
		t.Fatalf("destructive reserve = %q, %v", id, err)
	}
	if id, err := b.Reserve("queue", 0); id != "" || err != nil {
		t.Fatalf("empty destructive reserve = %q, %v", id, err)
	}
	if db.count(t, "linda_queue") != 0 || db.count(t, "linda_jobs") != 0 {
		t.Fatal("broker requires a saver or failed to consume jobs")
	}
}

func TestPostgresConcurrentClaimsAndSkipLocked(t *testing.T) {
	db := newTestDatabase(t, true, "")
	b := db.store.Broker()
	ctx := context.Background()
	const jobs = 80
	for i := 0; i < jobs; i++ {
		if err := b.Push("queue", fmt.Sprintf("job-%03d", i)); err != nil {
			t.Fatal(err)
		}
	}
	locker, err := db.admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Rollback(ctx)
	if _, err := locker.Exec(ctx, `SELECT 1 FROM `+db.store.resource.queue+` WHERE id = 'job-000' FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	skipped := requireLease(t, b, "queue", 60)
	if skipped.ID != "job-001" {
		t.Fatalf("SKIP LOCKED claim = %q", skipped.ID)
	}
	if err := b.AckLease(ctx, skipped); err != nil {
		t.Fatal(err)
	}
	if err := locker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{skipped.ID: true}
	var mu sync.Mutex
	var workers sync.WaitGroup
	for i := 0; i < 12; i++ {
		workers.Go(func() {
			for {
				lease, err := b.ReserveLease(ctx, "queue", 60)
				if err != nil {
					t.Error(err)
					return
				}
				if lease.ID == "" {
					return
				}
				mu.Lock()
				if seen[lease.ID] {
					t.Errorf("duplicate live claim: %s", lease.ID)
				}
				seen[lease.ID] = true
				mu.Unlock()
				if err := b.AckLease(ctx, lease); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	workers.Wait()
	if len(seen) != jobs || db.count(t, "linda_queue") != 0 {
		t.Fatalf("claimed %d of %d jobs", len(seen), jobs)
	}
}

func TestPostgresAtomicEnqueueAndDuplicateRollback(t *testing.T) {
	db := newTestDatabase(t, true, "")
	ctx := context.Background()
	b, s := db.store.Broker(), db.store.Saver()
	if b.AtomicWith(s) == nil {
		t.Fatal("shared views have no atomic coordinator")
	}
	job := unitJob()
	if err := db.store.Enqueue(ctx, job, 0); err != nil {
		t.Fatal(err)
	}
	duplicate := *job
	duplicate.Payload.Args = []interface{}{"must not replace"}
	if err := db.store.Enqueue(ctx, &duplicate, 0); !errors.Is(err, backend.ErrJobExists) {
		t.Fatalf("duplicate job = %v", err)
	}
	got, err := s.Get(job.ID)
	if err != nil || !reflect.DeepEqual(got, job) {
		t.Fatalf("duplicate changed data: %+v, %v", got, err)
	}
	if db.count(t, "linda_queue") != 1 {
		t.Fatal("duplicate changed queue")
	}
	// No foreign key: a queue entry can belong to a saver on another backend.
	if err := b.Push("queue", "orphan"); err != nil {
		t.Fatal(err)
	}
	orphan := unitJob()
	orphan.ID = "orphan"
	if err := db.store.Enqueue(ctx, orphan, 0); !errors.Is(err, backend.ErrJobExists) {
		t.Fatalf("duplicate queue = %v", err)
	}
	if _, err := s.Get(orphan.ID); !errors.Is(err, backend.ErrJobNotFound) {
		t.Fatalf("duplicate queue did not roll back data insert: %v", err)
	}
	// A data-only duplicate must not create a queue entry either.
	dataOnly := unitJob()
	dataOnly.ID = "data-only"
	if err := s.Put(dataOnly); err != nil {
		t.Fatal(err)
	}
	before := db.count(t, "linda_queue")
	if err := db.store.Enqueue(ctx, dataOnly, 0); !errors.Is(err, backend.ErrJobExists) {
		t.Fatal(err)
	}
	if db.count(t, "linda_queue") != before {
		t.Fatal("data duplicate enqueued a new entry")
	}
	// A SQL error in the second statement must roll back the first insert.
	db.exec(t, `ALTER TABLE `+db.store.resource.queue+` ADD CONSTRAINT reject_queue_test CHECK (id <> 'reject')`)
	rejected := unitJob()
	rejected.ID = "reject"
	if err := db.store.Enqueue(ctx, rejected, 0); err == nil {
		t.Fatal("queue constraint accepted rejected job")
	}
	if _, err := s.Get(rejected.ID); !errors.Is(err, backend.ErrJobNotFound) {
		t.Fatalf("queue SQL error did not roll back data: %v", err)
	}
	if err := db.store.Enqueue(ctx, &backend.Job{ID: "delayed", Queue: "queue"}, 60); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresAtomicFinishAndLeaseRecovery(t *testing.T) {
	db := newTestDatabase(t, true, "")
	ctx := context.Background()
	b, s := db.store.Broker(), db.store.Saver()
	job := unitJob()
	if err := db.store.Enqueue(ctx, job, 0); err != nil {
		t.Fatal(err)
	}
	old := requireLease(t, b, job.Queue, 60)
	db.exec(t, `UPDATE `+db.store.resource.queue+` SET available_at = clock_timestamp() - interval '1 second' WHERE id = $1`, job.ID)
	for _, call := range []func() error{
		func() error { return b.AckLease(ctx, old) },
		func() error { return b.ReleaseLease(ctx, old, 0) },
		func() error { return db.store.Finish(ctx, old, job, backend.Completion{}) },
	} {
		if err := call(); !errors.Is(err, backend.ErrLeaseLost) {
			t.Fatalf("expired but unreclaimed lease = %v", err)
		}
	}
	live := requireLease(t, b, job.Queue, 60)
	if live.Token == old.Token {
		t.Fatal("reclaimed lease reused its token")
	}
	if err := b.AckLease(ctx, old); !errors.Is(err, backend.ErrLeaseLost) {
		t.Fatalf("superseded acknowledgment = %v", err)
	}
	if err := b.ReleaseLease(ctx, old, 0); !errors.Is(err, backend.ErrLeaseLost) {
		t.Fatalf("superseded release = %v", err)
	}
	job.State.RunTimes = 1
	if err := db.store.Finish(ctx, old, job, backend.Completion{}); !errors.Is(err, backend.ErrLeaseLost) {
		t.Fatalf("stale Finish = %v", err)
	}
	if got, err := s.Get(job.ID); err != nil || got.State.RunTimes != 0 {
		t.Fatalf("stale Finish wrote data: %+v, %v", got, err)
	}
	if err := db.store.Finish(ctx, live, job, backend.Completion{Reschedule: true}); err != nil {
		t.Fatal(err)
	}
	rescheduled := requireLease(t, b, job.Queue, 60)
	if rescheduled.Token == live.Token {
		t.Fatal("rescheduled lease reused its token")
	}
	job.State.RunTimes = 2
	if err := db.store.Finish(ctx, rescheduled, job, backend.Completion{}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(job.ID)
	if err != nil || !reflect.DeepEqual(got, job) || db.count(t, "linda_queue") != 0 {
		t.Fatalf("atomic Finish = %+v, %v", got, err)
	}
}

func TestPostgresFinishRollbacks(t *testing.T) {
	db := newTestDatabase(t, true, "")
	ctx := context.Background()
	b, s := db.store.Broker(), db.store.Saver()
	job := unitJob()
	if err := db.store.Enqueue(ctx, job, 0); err != nil {
		t.Fatal(err)
	}
	lease := requireLease(t, b, job.Queue, 60)
	changed := *job
	changed.State.RunTimes = 99
	mismatch := changed
	mismatch.Queue = "other-queue"
	badJSON := changed
	badJSON.Payload.Args = []interface{}{func() {}}
	for _, call := range []func() error{
		func() error { return db.store.Finish(ctx, lease, &mismatch, backend.Completion{}) },
		func() error { return db.store.Finish(ctx, lease, &badJSON, backend.Completion{}) },
		func() error { return db.store.Finish(ctx, lease, &changed, backend.Completion{Delay: 1}) },
		func() error {
			return db.store.Finish(ctx, lease, &changed, backend.Completion{Reschedule: true, Delay: -1})
		},
	} {
		if err := call(); err == nil {
			t.Fatal("invalid completion accepted")
		}
	}
	got, err := s.Get(job.ID)
	if err != nil || !reflect.DeepEqual(got, job) || db.count(t, "linda_queue") != 1 {
		t.Fatalf("invalid Finish changed state: %+v, %v", got, err)
	}
	// A transition error after the data UPDATE must roll back the saved state.
	db.exec(t, `ALTER TABLE `+db.store.resource.queue+` ADD CONSTRAINT reject_reschedule_test CHECK (lease_token IS NOT NULL) NOT VALID`)
	if err := db.store.Finish(ctx, lease, &changed, backend.Completion{Reschedule: true}); err == nil {
		t.Fatal("injected queue transition error was ignored")
	}
	got, err = s.Get(job.ID)
	if err != nil || !reflect.DeepEqual(got, job) {
		t.Fatalf("SQL error committed saved state: %+v, %v", got, err)
	}
	db.exec(t, `ALTER TABLE `+db.store.resource.queue+` DROP CONSTRAINT reject_reschedule_test`)
	if err := s.Delete(job.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.store.Finish(ctx, lease, &changed, backend.Completion{}); !errors.Is(err, backend.ErrJobNotFound) {
		t.Fatalf("Finish without saved record = %v", err)
	}
	if db.count(t, "linda_queue") != 1 {
		t.Fatal("missing record Finish acknowledged the reservation")
	}
	if err := b.AckLease(ctx, lease); err != nil {
		t.Fatalf("failed Finish damaged lease: %v", err)
	}
}

func waitForLock(t *testing.T, db *testDatabase) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		err := db.admin.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE application_name = $1 AND wait_event_type = 'Lock')`, db.schema).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("operation did not wait on its expected database lock")
		case <-ticker.C:
		}
	}
}

func waitError(t *testing.T, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-time.After(6 * time.Second):
		t.Fatal("database operation did not finish")
		return nil
	}
}

func TestPostgresLeaseExpiryDuringLockWait(t *testing.T) {
	for _, waitingOn := range []string{"queue-ack", "job-finish"} {
		t.Run(waitingOn, func(t *testing.T) {
			db := newTestDatabase(t, true, "")
			ctx := context.Background()
			b, s := db.store.Broker(), db.store.Saver()
			job := unitJob()
			if err := db.store.Enqueue(ctx, job, 0); err != nil {
				t.Fatal(err)
			}
			lease := requireLease(t, b, job.Queue, 1)
			locker, err := db.admin.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer locker.Rollback(ctx)
			table := db.store.resource.queue
			if waitingOn == "job-finish" {
				table = db.store.resource.jobs
			}
			if _, err := locker.Exec(ctx, `SELECT 1 FROM `+table+` WHERE id = $1 FOR UPDATE`, job.ID); err != nil {
				t.Fatal(err)
			}
			changed := *job
			changed.State.RunTimes = 7
			result := make(chan error, 1)
			go func() {
				if waitingOn == "queue-ack" {
					result <- b.AckLease(ctx, lease)
				} else {
					result <- db.store.Finish(ctx, lease, &changed, backend.Completion{})
				}
			}()
			waitForLock(t, db)
			// PostgreSQL's clock, not a simulated Go clock, passes the expiry
			// while the acknowledgment or state update waits on a row lock.
			if _, err := locker.Exec(ctx, `SELECT pg_sleep(1.05)`); err != nil {
				t.Fatal(err)
			}
			if err := locker.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := waitError(t, result); !errors.Is(err, backend.ErrLeaseLost) {
				t.Fatalf("expired lock-wait completion = %v", err)
			}
			got, err := s.Get(job.ID)
			if err != nil || !reflect.DeepEqual(got, job) || db.count(t, "linda_queue") != 1 {
				t.Fatalf("expired completion changed state: %+v, %v", got, err)
			}
		})
	}
}

func TestPostgresContextTimeoutAndCloseCancellation(t *testing.T) {
	db := newTestDatabase(t, true, "")
	ctx := context.Background()
	job := unitJob()
	if err := db.store.Enqueue(ctx, job, 0); err != nil {
		t.Fatal(err)
	}
	locker, err := db.admin.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Rollback(ctx)
	if _, err := locker.Exec(ctx, `SELECT 1 FROM `+db.store.resource.jobs+` WHERE id = $1 FOR UPDATE`, job.ID); err != nil {
		t.Fatal(err)
	}
	shortURL, err := url.Parse(db.url)
	if err != nil {
		t.Fatal(err)
	}
	query := shortURL.Query()
	query.Set("timeout", "40")
	shortURL.RawQuery = query.Encode()
	short, err := Open(ctx, shortURL.String())
	if err != nil {
		t.Fatal(err)
	}
	defer short.Close()
	start := time.Now()
	if err := short.Saver().Put(job); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("bounded operation = %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("40ms operation timeout did not bound a lock wait")
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := db.store.Broker().PushContext(canceled, "queue", "canceled"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled publish = %v", err)
	}
	// Store.Close must cancel an active query before pgxpool.Close waits for it.
	result := make(chan error, 1)
	go func() { result <- db.store.Saver().Put(job) }()
	waitForLock(t, db)
	start = time.Now()
	if err := db.store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := waitError(t, result); err == nil {
		t.Fatal("Close did not cancel the blocked query")
	}
	if time.Since(start) > time.Second {
		t.Fatal("Close waited for the operation timeout instead of canceling")
	}
	if err := db.store.Broker().Push("queue", "after-close"); !errors.Is(err, backend.ErrNotConnected) {
		t.Fatalf("closed Store view = %v", err)
	}
}

func TestPostgresPoolOwnershipReconnectAndConcurrentLifecycle(t *testing.T) {
	db := newTestDatabase(t, true, "")
	ctx := context.Background()
	b, s := db.store.Broker(), db.store.Saver()
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(unitJob()); err != nil {
		t.Fatalf("closing broker view affected saver: %v", err)
	}
	if err := b.Push("queue", "disconnected"); !errors.Is(err, backend.ErrNotConnected) {
		t.Fatal(err)
	}
	b = db.store.Broker()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := b.Push("queue", "alive"); err != nil {
		t.Fatalf("closing saver view affected broker: %v", err)
	}
	s = db.store.Saver()
	if b.AtomicWith(s) == nil {
		t.Fatal("shared views do not coordinate")
	}
	standaloneB, standaloneS := &Broker{}, &Saver{}
	defer standaloneB.Close()
	defer standaloneS.Close()
	if err := standaloneB.Connect(db.url, time.Second); err != nil {
		t.Fatal(err)
	}
	if err := standaloneS.Connect(db.url, time.Second); err != nil {
		t.Fatal(err)
	}
	if standaloneB.AtomicWith(standaloneS) != nil || standaloneB.AtomicWith(s) != nil {
		t.Fatal("independent pools were treated as atomic")
	}
	for _, driver := range []interface {
		Connect(string, time.Duration) error
	}{standaloneB, standaloneS} {
		if err := driver.Connect("postgres://127.0.0.1:1/db?sslmode=disable", 100*time.Millisecond); err == nil {
			t.Fatal("failed reconnect accepted")
		}
	}
	if err := standaloneB.Push("queue", "after-reconnect-error"); err != nil {
		t.Fatalf("failed reconnect damaged broker: %v", err)
	}
	if _, err := standaloneS.Get("job"); err != nil {
		t.Fatalf("failed reconnect damaged saver: %v", err)
	}
	// Connecting a borrowed view detaches it and owns only its new independent
	// resource. Its close must not close the original Store.
	if err := b.Connect(db.url, time.Second); err != nil {
		t.Fatal(err)
	}
	if b.AtomicWith(s) != nil {
		t.Fatal("reconnected view kept old atomic relationship")
	}
	if err := b.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetContext(ctx, "job"); err != nil {
		t.Fatal(err)
	}
	var callers sync.WaitGroup
	for worker := 0; worker < 4; worker++ {
		worker := worker
		callers.Go(func() {
			for iteration := 0; iteration < 5; iteration++ {
				if worker == 0 {
					_ = standaloneB.Close()
					_ = standaloneS.Close()
					if err := standaloneB.Connect(db.url, time.Second); err != nil {
						t.Error(err)
					}
					if err := standaloneS.Connect(db.url, time.Second); err != nil {
						t.Error(err)
					}
					continue
				}
				id := fmt.Sprintf("concurrent-%d-%d", worker, iteration)
				// Calls racing with Close may fail; all must remain race-free and
				// must never close a shared or newly reconnected pool by mistake.
				_ = standaloneB.Push("queue", id)
				_, _ = standaloneB.Reserve("queue", 0)
				_ = standaloneS.Put(&backend.Job{ID: id, Queue: "queue"})
				_, _ = standaloneS.Get(id)
				_ = standaloneS.Delete(id)
			}
		})
	}
	callers.Wait()
}

func TestPostgresConcurrentDuplicateEnqueue(t *testing.T) {
	db := newTestDatabase(t, true, "")
	var success, duplicate atomic.Int64
	var callers sync.WaitGroup
	for i := 0; i < 12; i++ {
		callers.Go(func() {
			err := db.store.Enqueue(context.Background(), unitJob(), 0)
			if err == nil {
				success.Add(1)
			} else if errors.Is(err, backend.ErrJobExists) {
				duplicate.Add(1)
			} else {
				t.Error(err)
			}
		})
	}
	callers.Wait()
	if success.Load() != 1 || duplicate.Load() != 11 || db.count(t, "linda_jobs") != 1 || db.count(t, "linda_queue") != 1 {
		t.Fatalf("concurrent duplicates: success=%d duplicate=%d", success.Load(), duplicate.Load())
	}
}

func TestPostgresLegacyReservationFlow(t *testing.T) {
	db := newTestDatabase(t, true, "")
	b := db.store.Broker()
	if err := b.Push("queue", "job"); err != nil {
		t.Fatal(err)
	}
	// ID-only Delete must not remove unreserved ready jobs.
	if err := b.Delete("queue", "job"); err != nil {
		t.Fatal(err)
	}
	if err := b.Release("queue", "job", 0); !errors.Is(err, backend.ErrLeaseLost) {
		t.Fatalf("release unreserved = %v", err)
	}
	if id, err := b.Reserve("queue", 60); id != "job" || err != nil {
		t.Fatalf("legacy Reserve = %q, %v", id, err)
	}
	if err := b.Release("queue", "job", 0); err != nil {
		t.Fatal(err)
	}
	if id, err := b.Reserve("queue", 60); id != "job" || err != nil {
		t.Fatalf("legacy Reserve released = %q, %v", id, err)
	}
	if err := b.Delete("queue", "job"); err != nil {
		t.Fatal(err)
	}
	if id, err := b.Reserve("queue", 60); id != "" || err != nil {
		t.Fatalf("legacy Reserve empty = %q, %v", id, err)
	}
}

func TestPostgresEligibilityIndexWithFutureBacklog(t *testing.T) {
	db := newTestDatabase(t, true, "")
	db.exec(t, `INSERT INTO `+db.store.resource.queue+` (queue, id, available_at)
		SELECT 'queue', 'future-' || n, clock_timestamp() + interval '1 day' FROM generate_series(1, 5000) AS n`)
	db.exec(t, `ANALYZE `+db.store.resource.queue)
	ctx := context.Background()
	rows, err := db.admin.Query(ctx, `EXPLAIN (COSTS OFF) SELECT id FROM `+db.store.resource.queue+`
		WHERE queue = 'queue' AND available_at <= statement_timestamp()
		ORDER BY available_at, sequence FOR UPDATE SKIP LOCKED LIMIT 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line)
		plan.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	text := plan.String()
	if !strings.Contains(text, "linda_queue_available_idx") || !strings.Contains(text, "Index Cond:") || !strings.Contains(text, "available_at <= statement_timestamp()") {
		t.Fatalf("future backlog did not use an eligibility range index:\n%s", text)
	}
	t.Logf("future backlog claim plan:\n%s", text)
	requireNoJob(t, db.store.Broker(), "queue")
}

func TestPostgresCanceledAtomicWritesRollBack(t *testing.T) {
	for _, operation := range []string{"enqueue", "finish-ack", "finish-reschedule"} {
		t.Run(operation, func(t *testing.T) {
			db := newTestDatabase(t, true, "")
			ctx := context.Background()
			b, s := db.store.Broker(), db.store.Saver()
			job := unitJob()
			var lease backend.Reservation
			completion := backend.Completion{Reschedule: operation == "finish-reschedule"}
			if operation != "enqueue" {
				if err := db.store.Enqueue(ctx, job, 0); err != nil {
					t.Fatal(err)
				}
				lease = requireLease(t, b, job.Queue, 60)
			}
			locker, err := db.admin.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer locker.Rollback(ctx)
			// SHARE lets Finish lock the reservation and update the saved job,
			// but blocks the final queue INSERT, UPDATE or DELETE. Cancellation
			// must roll back the already executed data write in every case.
			if _, err := locker.Exec(ctx, `LOCK TABLE `+db.store.resource.queue+` IN SHARE MODE`); err != nil {
				t.Fatal(err)
			}
			opCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			changed := *job
			changed.State.RunTimes = 1
			result := make(chan error, 1)
			go func() {
				if operation == "enqueue" {
					result <- db.store.Enqueue(opCtx, job, 0)
				} else {
					result <- db.store.Finish(opCtx, lease, &changed, completion)
				}
			}()
			waitForLock(t, db)
			cancel()
			if err := waitError(t, result); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled %s = %v", operation, err)
			}
			if err := locker.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if operation == "enqueue" {
				if db.count(t, "linda_jobs") != 0 || db.count(t, "linda_queue") != 0 {
					t.Fatal("canceled Enqueue committed saved data or a queue entry")
				}
				if err := db.store.Enqueue(ctx, job, 0); err != nil {
					t.Fatalf("canceled transaction leaked locks or damaged pool: %v", err)
				}
				lease = requireLease(t, b, job.Queue, 60)
			} else {
				if got, err := s.Get(job.ID); err != nil || !reflect.DeepEqual(got, job) || db.count(t, "linda_queue") != 1 {
					t.Fatalf("canceled Finish changed state: %+v, %v", got, err)
				}
			}
			// The same pool and original lease must remain usable after the
			// cancellation, including when the failed completion rescheduled.
			if err := db.store.Finish(ctx, lease, &changed, completion); err != nil {
				t.Fatalf("Finish after cancellation = %v", err)
			}
			if got, err := s.Get(job.ID); err != nil || !reflect.DeepEqual(got, &changed) {
				t.Fatalf("recovered Finish saved state = %+v, %v", got, err)
			}
			if completion.Reschedule {
				rescheduled := requireLease(t, b, job.Queue, 60)
				if rescheduled.Token == lease.Token {
					t.Fatal("recovered reschedule reused the old lease token")
				}
				if err := b.AckLease(ctx, rescheduled); err != nil {
					t.Fatal(err)
				}
			}
			if db.count(t, "linda_queue") != 0 {
				t.Fatal("recovered completion left a queue entry")
			}
		})
	}
}

func TestPostgresSQLFailuresArePreserved(t *testing.T) {
	db := newTestDatabase(t, true, "")
	db.exec(t, `DROP TABLE `+db.store.resource.jobs)
	_, err := db.store.Saver().Get("job")
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42P01" || errors.Is(err, backend.ErrJobNotFound) {
		t.Fatalf("missing table error was hidden: %v", err)
	}
	if err := db.store.Enqueue(context.Background(), unitJob(), 0); err == nil || strings.Contains(err.Error(), "already exists") {
		t.Fatalf("missing table Enqueue error = %v", err)
	}
}
