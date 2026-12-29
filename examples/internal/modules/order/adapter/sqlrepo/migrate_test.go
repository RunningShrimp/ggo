package sqlrepo

import (
	"context"
	"database/sql"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/examples/internal/modules/order/domain"
	"github.com/RunningShrimp/ggo/kit/outbox"
	_ "modernc.org/sqlite"
)

func TestUpgradeOrderOutbox(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, `CREATE TABLE order_outbox (id TEXT PRIMARY KEY,aggregate_id TEXT,tenant TEXT,topic TEXT,idempotency_key TEXT,payload TEXT,created_at INTEGER,published_at INTEGER);
 INSERT INTO order_outbox VALUES ('ok','a','t','order.created','k','{}',1000000000,2000000000),('pending','a','t','order.created','id','{"x":1}',1000000000,0)`)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := InitSchema(ctx, db); err != nil {
			t.Fatal(err)
		}
	}
	var n int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM ggo_outbox WHERE status='published' AND published_at IS NOT NULL").Scan(&n); err != nil || n != 1 {
		t.Fatalf("published %d: %v", n, err)
	}
	s, err := outbox.NewSQLStore(outbox.WithDB(db), outbox.WithDialect(outbox.DialectSQLite))
	if err != nil {
		t.Fatal(err)
	}
	recs, err := s.Claim(ctx, outbox.ClaimRequest{OwnerID: "test", Limit: 5, LeaseTTL: time.Minute, Now: time.Now()})
	if err != nil || len(recs) != 1 || recs[0].ID != "pending" || recs[0].IdempotencyKey != "id" || string(recs[0].Payload) != `{"x":1}` || recs[0].CreatedAt.Unix() != 1 {
		t.Fatalf("%+v: %v", recs, err)
	}
	if err := s.MarkPublished(ctx, "pending", "test", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := InitSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM ggo_outbox WHERE status='published'").Scan(&n); err != nil || n != 2 {
		t.Fatalf("restarted %d: %v", n, err)
	}
}

func TestWriteUsesInjectedTraceInjector(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if err := InitSchema(ctx, db); err != nil {
		t.Fatal(err)
	}
	const wantTP = "00-11111111111111111111111111111111-2222222222222222-01"
	r, err := New(
		WithDB(db),
		WithTraceInjector(func(_ context.Context, h map[string]string) {
			h["traceparent"] = wantTP
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Write(ctx, domain.OutboxEvent{
		ID:          "evt-1",
		AggregateID: "ord-1",
		Tenant:      "t1",
		Topic:       "order.created",
		Payload:     []byte(`{"ok":true}`),
		CreatedAt:   time.Unix(10, 0).UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	var gotTP string
	if err := db.QueryRowContext(ctx, `SELECT traceparent FROM ggo_outbox WHERE id = 'evt-1'`).Scan(&gotTP); err != nil {
		t.Fatal(err)
	}
	if gotTP != wantTP {
		t.Fatalf("traceparent = %q, want %q", gotTP, wantTP)
	}
}
