//go:build integration

package outbox_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/outbox"
	_ "github.com/jackc/pgx/v5/stdlib"
)

type sink struct {
	mu    sync.Mutex
	count map[string]int
}

func (s *sink) Publish(_ context.Context, m spi.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.count[m.ID]++
	if m.Type == "poison" {
		return errors.New("poison")
	}
	return nil
}

func TestOutboxSQLStore_PostgresMultiReplicaSkipLocked(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	dsn := os.Getenv("GGO_OUTBOX_POSTGRES_DSN")
	if dsn == "" {
		t.Fatal("run scripts/interop_outbox.sh with rootless Podman")
	}
	db, e := sql.Open("pgx", dsn)
	check(t, e)
	defer db.Close()
	db.SetMaxOpenConns(16)
	ddl, e := os.ReadFile("../../kit/outbox/postgres.sql")
	check(t, e)
	_, e = db.ExecContext(ctx, string(ddl))
	check(t, e)
	tx, e := db.BeginTx(ctx, nil)
	check(t, e)
	defer tx.Rollback()
	store, e := outbox.NewSQLStore(outbox.WithDB(db), outbox.WithTxExtractor(func(context.Context) outbox.DBTX { return tx }))
	check(t, e)
	for i := range 1000 {
		kind := "order.created"
		if i%50 == 0 {
			kind = "poison"
		}
		check(t, store.Enqueue(ctx, outbox.Record{ID: fmt.Sprint(i), Topic: "orders", EventType: kind, Payload: []byte("{}"), MaxAttempts: 3}))
	}
	check(t, tx.Commit())
	pub := &sink{count: make(map[string]int)}
	ready := make(chan struct{})
	finished := make(chan error, 3)
	for i := range 3 {
		r, err := outbox.NewRelay(outbox.WithStore(store), outbox.WithPublisher(pub), outbox.WithOwnerID(fmt.Sprint(i)), outbox.WithConcurrency(4), outbox.WithBaseBackoff(time.Millisecond))
		check(t, err)
		go func() {
			<-ready
			for ctx.Err() == nil {
				p, n, d, err := r.Flush(ctx)
				if err != nil {
					finished <- err
					return
				}
				if p+n+d == 0 {
					var remaining int
					if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM ggo_outbox WHERE status IN ('pending','leased')").Scan(&remaining); err != nil || remaining == 0 {
						finished <- err
						return
					}
					time.Sleep(time.Millisecond)
				}
			}
			finished <- ctx.Err()
		}()
	}
	close(ready)
	for range 3 {
		check(t, <-finished)
	}
	var sent, dead int
	check(t, db.QueryRowContext(ctx, "SELECT count(*) FILTER (WHERE status='published' AND event_type='order.created'), count(*) FILTER (WHERE status='dead_letter' AND attempts=3 AND event_type='poison') FROM ggo_outbox").Scan(&sent, &dead))
	if sent != 980 || dead != 20 || len(pub.count) != 1000 {
		t.Fatalf("sent=%d dead=%d unique=%d", sent, dead, len(pub.count))
	}
	for i := range 1000 {
		want := 1
		if i%50 == 0 {
			want = 3
		}
		if got := pub.count[fmt.Sprint(i)]; got != want {
			t.Fatalf("id=%d attempts %d want %d", i, got, want)
		}
	}
	t.Logf("3 replicas, published=%d, dead_letter=%d, duplicates=0, missing=0", sent, dead)
}
