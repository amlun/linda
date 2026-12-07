package postgres

import (
	"context"
	"errors"
	"net/url"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/amlun/linda/backend"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestPostgresConcurrentFinishConsumesLeaseOnce(t *testing.T) {
	for _, reschedule := range []bool{false, true} {
		name := "ack"
		if reschedule {
			name = "reschedule"
		}
		t.Run(name, func(t *testing.T) {
			db := newTestDatabase(t, true, "")
			ctx := context.Background()
			b, s := db.store.Broker(), db.store.Saver()
			job := unitJob()
			if err := db.store.Enqueue(ctx, job, 0); err != nil {
				t.Fatal(err)
			}
			lease := requireLease(t, b, job.Queue, 60)
			completion := backend.Completion{Reschedule: reschedule}
			const attempts = 8
			var success, lost, winner atomic.Int64
			var callers sync.WaitGroup
			start := make(chan struct{})
			for i := range attempts {
				callers.Go(func() {
					<-start
					changed := *job
					changed.State.RunTimes = int64(i + 1)
					err := db.store.Finish(ctx, lease, &changed, completion)
					switch {
					case err == nil:
						success.Add(1)
						winner.Store(changed.State.RunTimes)
					case errors.Is(err, backend.ErrLeaseLost):
						lost.Add(1)
					default:
						t.Errorf("concurrent Finish = %v", err)
					}
				})
			}
			close(start)
			callers.Wait()
			if success.Load() != 1 || lost.Load() != attempts-1 {
				t.Fatalf("Finish results: success=%d lost=%d", success.Load(), lost.Load())
			}
			want := *job
			want.State.RunTimes = winner.Load()
			if got, err := s.Get(job.ID); err != nil || !reflect.DeepEqual(got, &want) {
				t.Fatalf("losing Finish overwrote winning state: %+v, %v; want %+v", got, err, want)
			}
			if reschedule {
				if db.count(t, "linda_queue") != 1 {
					t.Fatal("concurrent reschedules created extra queue entries")
				}
				next := requireLease(t, b, job.Queue, 60)
				if next.Token == lease.Token {
					t.Fatal("new attempt reused the completed lease token")
				}
				if err := b.AckLease(ctx, next); err != nil {
					t.Fatal(err)
				}
			}
			if db.count(t, "linda_queue") != 0 {
				t.Fatal("completion left a queue entry")
			}
		})
	}
}

func TestPostgresLeaseChecksIgnoreConnectionIsolationDefault(t *testing.T) {
	for _, isolation := range []string{"repeatable read", "serializable"} {
		for _, operation := range []string{"ack", "release", "finish"} {
			t.Run(isolation+"/"+operation, func(t *testing.T) {
				db := newTestDatabase(t, true, "")
				ctx := context.Background()
				store, err := Open(ctx, db.url+"&default_transaction_isolation="+url.PathEscape(isolation))
				if err != nil {
					t.Fatal(err)
				}
				defer store.Close()
				b, s := store.Broker(), store.Saver()
				job := unitJob()
				if err := store.Enqueue(ctx, job, 0); err != nil {
					t.Fatal(err)
				}
				lease := requireLease(t, b, job.Queue, 60)
				locker, err := db.admin.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer locker.Rollback(ctx)
				newLease := lease
				newLease.Token = "replacement-owner"
				if _, err := locker.Exec(ctx, `UPDATE `+store.resource.queue+` SET lease_token = $1 WHERE queue = $2 AND id = $3`, newLease.Token, job.Queue, job.ID); err != nil {
					t.Fatal(err)
				}
				changed := *job
				changed.State.RunTimes = 1
				result := make(chan error, 1)
				go func() {
					switch operation {
					case "ack":
						result <- b.AckLease(ctx, lease)
					case "release":
						result <- b.ReleaseLease(ctx, lease, 0)
					default:
						result <- store.Finish(ctx, lease, &changed, backend.Completion{})
					}
				}()
				waitForLock(t, db)
				if err := locker.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := waitError(t, result); !errors.Is(err, backend.ErrLeaseLost) {
					t.Fatalf("superseded lease with %s default = %v", isolation, err)
				}
				if got, err := s.Get(job.ID); err != nil || !reflect.DeepEqual(got, job) || db.count(t, "linda_queue") != 1 {
					t.Fatalf("superseded completion changed state: %+v, %v", got, err)
				}
				// The replacement owner's token must remain intact and usable.
				if err := store.Finish(ctx, newLease, &changed, backend.Completion{}); err != nil {
					t.Fatalf("replacement owner could not finish: %v", err)
				}
			})
		}
	}
}

func TestPostgresRoutingIndexErrorRollsBack(t *testing.T) {
	db := newTestDatabase(t, true, "")
	ctx := context.Background()
	job := unitJob()
	// Nonrepeating text exceeds B-tree tuple limits even on servers built
	// with larger pages. The saved queue field is not indexed, so Enqueue
	// must roll back its first insert when the second insert rejects the key.
	if err := db.admin.QueryRow(ctx, `SELECT string_agg(md5(n::text), '') FROM generate_series(1, 2048) AS n`).Scan(&job.Queue); err != nil {
		t.Fatal(err)
	}
	err := db.store.Enqueue(ctx, job, 0)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "54000" || errors.Is(err, backend.ErrJobExists) {
		t.Fatalf("oversized routing key = %v; want PostgreSQL program_limit_exceeded", err)
	}
	if db.count(t, "linda_jobs") != 0 || db.count(t, "linda_queue") != 0 {
		t.Fatal("index error committed part of Enqueue")
	}
	job.Queue = "queue"
	if err := db.store.Enqueue(ctx, job, 0); err != nil {
		t.Fatalf("index error left partial data or damaged the pool: %v", err)
	}
	lease := requireLease(t, db.store.Broker(), job.Queue, 60)
	if err := db.store.Finish(ctx, lease, job, backend.Completion{}); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresURLSettingsReachServerUnchanged(t *testing.T) {
	db := newTestDatabase(t, false, "")
	ctx := context.Background()
	store, err := Open(ctx, db.url+"&application_name=linda%20worker+dispatch;test&options=-c%20statement_timeout%3D4000&default_transaction_isolation=repeatable%20read")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var application, timeout, isolation string
	if err := store.resource.pool.QueryRow(ctx, `SELECT current_setting('application_name'), current_setting('statement_timeout'), current_setting('default_transaction_isolation')`).Scan(&application, &timeout, &isolation); err != nil {
		t.Fatal(err)
	}
	if application != "linda worker+dispatch;test" || timeout != "4s" || isolation != "repeatable read" {
		t.Fatalf("server settings = application %q, timeout %q, isolation %q", application, timeout, isolation)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	job := unitJob()
	if err := store.Enqueue(ctx, job, 0); err != nil {
		t.Fatal(err)
	}
	lease := requireLease(t, store.Broker(), job.Queue, 60)
	job.State.RunTimes = 1
	if err := store.Finish(ctx, lease, job, backend.Completion{}); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Saver().Get(job.ID); err != nil || !reflect.DeepEqual(got, job) {
		t.Fatalf("configured Store completion = %+v, %v", got, err)
	}
}
