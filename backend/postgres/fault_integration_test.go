package postgres

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/amlun/linda/backend"
	"github.com/jackc/pgx/v5/pgconn"
)

// Terminate only the operation blocked by this test's table lock. The unique
// application name, database, role, active state and PID keep other sessions out
// of the fault injection, including tests running against the same server.
func terminateBlockedOperation(t *testing.T, db *testDatabase, statement string) {
	t.Helper()
	waitForLock(t, db)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var pid int32
	var query string
	if err := db.admin.QueryRow(ctx, `SELECT pid, query FROM pg_stat_activity
		WHERE datname = current_database() AND usename = current_user
		AND application_name = $1 AND state = 'active'
		AND wait_event_type = 'Lock' AND backend_type = 'client backend'`, db.schema).Scan(&pid, &query); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(strings.TrimSpace(query), statement) || !strings.Contains(query, db.store.resource.queue) {
		t.Fatalf("unexpected blocked operation for PID %d: %s", pid, query)
	}
	var terminated bool
	if err := db.admin.QueryRow(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity
		WHERE pid = $1 AND datname = current_database() AND usename = current_user
		AND application_name = $2 AND state = 'active'
		AND wait_event_type = 'Lock' AND backend_type = 'client backend'`, pid, db.schema).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate test operation PID %d = %v, %v", pid, terminated, err)
	}
}

func TestPostgresConnectionLossRollsBackAndRecovers(t *testing.T) {
	for _, operation := range []string{"enqueue", "finish"} {
		t.Run(operation, func(t *testing.T) {
			db := newTestDatabase(t, true, "")
			ctx := context.Background()
			b, s := db.store.Broker(), db.store.Saver()
			job := unitJob()
			var lease backend.Reservation
			if operation == "finish" {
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
			// SHARE permits Finish's SELECT FOR UPDATE but blocks the queue
			// INSERT/DELETE. Both operations therefore save the job first and
			// then wait on their second write before the connection is killed.
			if _, err := locker.Exec(ctx, `LOCK TABLE `+db.store.resource.queue+` IN SHARE MODE`); err != nil {
				t.Fatal(err)
			}
			changed := *job
			changed.State.RunTimes = 1
			result := make(chan error, 1)
			statement := "INSERT INTO"
			if operation == "enqueue" {
				go func() { result <- db.store.Enqueue(ctx, job, 0) }()
			} else {
				statement = "DELETE FROM"
				go func() { result <- db.store.Finish(ctx, lease, &changed, backend.Completion{}) }()
			}
			terminateBlockedOperation(t, db, statement)
			err = waitError(t, result)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "57P01" {
				t.Fatalf("connection loss = %v; want PostgreSQL admin_shutdown", err)
			}
			if err := locker.Rollback(ctx); err != nil {
				t.Fatal(err)
			}

			if operation == "enqueue" {
				if db.count(t, "linda_jobs") != 0 || db.count(t, "linda_queue") != 0 {
					t.Fatal("connection loss committed part of Enqueue")
				}
				if err := db.store.Enqueue(ctx, job, 0); err != nil {
					t.Fatalf("Enqueue could not recover with its existing pool: %v", err)
				}
				if got, err := s.Get(job.ID); err != nil || !reflect.DeepEqual(got, job) {
					t.Fatalf("recovered enqueue saved job = %+v, %v", got, err)
				}
				lease = requireLease(t, b, job.Queue, 60)
			} else {
				if got, err := s.Get(job.ID); err != nil || !reflect.DeepEqual(got, job) || db.count(t, "linda_queue") != 1 {
					t.Fatalf("connection loss committed part of Finish: %+v, %v", got, err)
				}
			}
			// Reusing the original lease after a failed Finish also proves that
			// the interrupted transaction did not acknowledge or replace it.
			if err := db.store.Finish(ctx, lease, &changed, backend.Completion{}); err != nil {
				t.Fatalf("Finish could not recover with its existing pool and lease: %v", err)
			}
			if got, err := s.Get(job.ID); err != nil || !reflect.DeepEqual(got, &changed) || db.count(t, "linda_queue") != 0 {
				t.Fatalf("recovered completion = %+v, %v", got, err)
			}
		})
	}
}
