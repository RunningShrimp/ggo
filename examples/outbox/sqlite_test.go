// The examples module owns the SQLite driver so kit remains stdlib-only.
package outbox_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/kit/data/sqltx"
	"github.com/RunningShrimp/ggo/kit/outbox"
	_ "modernc.org/sqlite"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestOutboxSQLStore_SQLiteClaimAndRetry(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "events.db")+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	check(t, err)
	defer db.Close()
	ddl, err := os.ReadFile("../../kit/outbox/sqlite.sql")
	check(t, err)
	for range 2 {
		_, err = db.ExecContext(ctx, string(ddl))
		check(t, err)
	}
	sqlStore, err := outbox.NewSQLStore(outbox.WithDB(db), outbox.WithDialect(outbox.DialectSQLite),
		outbox.WithDefaultMaxAttempts(3), outbox.WithTxExtractor(func(ctx context.Context) outbox.DBTX {
			return sqltx.Executor(ctx, db)
		}))
	check(t, err)
	var store outbox.Store = sqlStore
	now := time.Now().UTC().Truncate(time.Second)
	rec := outbox.Record{ID: "id-1", AggregateID: "order-1", Tenant: "tenant", Topic: "orders",
		Key: "k", EventType: "order.paid", Source: "/checkout", Subject: "order", ContentType: "application/json",
		IdempotencyKey: "once", TraceParent: "trace", Headers: map[string]string{"x": "a"}, Payload: []byte("{}"), CreatedAt: now}
	tx, err := db.BeginTx(ctx, nil)
	check(t, err)
	check(t, store.Enqueue(sqltx.WithTx(ctx, db, tx), rec))
	check(t, tx.Rollback())
	claim := func(owner string, n int) []outbox.Record {
		t.Helper()
		rows, err := store.Claim(ctx, outbox.ClaimRequest{OwnerID: owner, Limit: 10, LeaseTTL: time.Minute, Now: now})
		check(t, err)
		if len(rows) != n {
			t.Fatalf("owner %s claimed %d, want %d at %v", owner, len(rows), n, now)
		}
		return rows
	}
	claim("a", 0)
	check(t, store.Enqueue(ctx, rec))
	for _, invalid := range []outbox.ClaimRequest{
		{Limit: 1, LeaseTTL: time.Second, Now: now},
		{OwnerID: "a", Limit: 1001, LeaseTTL: time.Second, Now: now},
		{OwnerID: "a", Limit: 1, Now: now},
		{OwnerID: "a", Limit: 1, LeaseTTL: time.Second},
	} {
		if _, err := store.Claim(ctx, invalid); err == nil {
			t.Fatalf("accepted invalid claim %+v", invalid)
		}
	}
	got := claim("a", 1)[0]
	rec.Status, rec.LockedBy, rec.MaxAttempts = outbox.StatusLeased, "a", 3
	rec.LockedUntil, rec.NextAttemptAt = now.Add(time.Minute), now
	if !reflect.DeepEqual(got, rec) {
		t.Fatalf("got %#v, want %#v", got, rec)
	}
	claim("b", 0)
	now = rec.LockedUntil
	claim("b", 1)
	if err := store.MarkPublished(ctx, rec.ID, "a", now); err == nil {
		t.Fatal("stale owner acknowledged")
	}
	if err := store.Reschedule(ctx, rec.ID, "b", -1, now, "invalid"); err == nil {
		t.Fatal("accepted negative attempt count")
	}
	check(t, store.Reschedule(ctx, rec.ID, "b", 1, now.Add(time.Hour), "retry"))
	claim("c", 0)
	now = now.Add(time.Hour)
	retry := claim("c", 1)[0]
	if retry.Attempts != 1 || retry.LastError != "retry" {
		t.Fatalf("lost attempt data: %+v", retry)
	}
	check(t, store.MarkPublished(ctx, rec.ID, "c", now))
	check(t, store.MarkPublished(ctx, rec.ID, "c", now.Add(time.Second)))
	var published time.Time
	check(t, db.QueryRowContext(ctx, "SELECT published_at FROM ggo_outbox WHERE id=?", rec.ID).Scan(&published))
	if !published.Equal(now) {
		t.Fatal("second ack changed timestamp")
	}
	check(t, store.Enqueue(ctx, outbox.Record{ID: "id-2", Topic: "orders", Payload: []byte("bad"), CreatedAt: now}))
	if row := claim("d", 1)[0]; row.ContentType != "application/json" || row.Headers == nil || row.MaxAttempts != 3 {
		t.Fatalf("missing defaults: %+v", row)
	}
	check(t, store.MarkDeadLetter(ctx, "id-2", "d", 3, "poison", now))
	now = now.Add(24 * time.Hour)
	claim("e", 0)
	var count int
	check(t, db.QueryRowContext(ctx, "SELECT count(*) FROM ggo_outbox WHERE status='dead_letter' AND last_error='poison' AND attempts=3").Scan(&count))
	if count != 1 {
		t.Fatalf("dead letters: %d", count)
	}
}

func TestSQLInboxAtomic(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "inbox.db")+"?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)")
	check(t, err)
	defer db.Close()
	ddl, err := os.ReadFile("../../kit/outbox/sqlite.sql")
	check(t, err)
	_, err = db.ExecContext(ctx, string(ddl))
	check(t, err)
	s, err := outbox.NewSQLStore(outbox.WithDB(db), outbox.WithDialect(outbox.DialectSQLite))
	check(t, err)
	var inbox outbox.InboxStore = s
	for i := range 20 {
		t.Run("same-key", func(t *testing.T) {
			dup, e := inbox.MarkSeen(ctx, "consumer", "id", time.Hour)
			check(t, e)
			if dup != (i > 0) {
				t.Fatal("bad claim")
			}
		})
	}
	check(t, inbox.Delete(ctx, "consumer", "id"))
	if dup, err := inbox.MarkSeen(ctx, "consumer", "id", time.Hour); dup || err != nil {
		t.Fatal(dup, err)
	}

	db.SetMaxOpenConns(4)
	var wg sync.WaitGroup
	var winners atomic.Int32
	for range 20 {
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("inbox.MarkSeen panicked: %v", r)
				}
			}()
			dup, e := inbox.MarkSeen(ctx, "parallel", "id", time.Hour)
			if e != nil {
				t.Error(e)
			} else if !dup {
				winners.Add(1)
			}
		})
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatal(winners.Load())
	}
	if _, err := db.ExecContext(ctx, "UPDATE ggo_inbox SET expires_at=CURRENT_TIMESTAMP WHERE consumer='parallel'"); err != nil {
		t.Fatal(err)
	}
	if deleted, err := s.PurgeExpired(ctx, time.Now().Add(time.Second)); err != nil || deleted != 1 {
		t.Fatalf("purge %d: %v", deleted, err)
	}
	if dup, err := inbox.MarkSeen(ctx, "consumer", "id", time.Hour); err != nil || !dup {
		t.Fatal("purge affected live entry")
	}
}
