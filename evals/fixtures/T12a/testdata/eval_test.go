package main

import (
	"context"
	"database/sql"
	"sync"
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
	_ "modernc.org/sqlite"
)

func TestEvalT12aPaymentReplay(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err = db.Exec("CREATE TABLE payments(tenant TEXT, payment_key TEXT, order_id TEXT, cents INTEGER, PRIMARY KEY(tenant,payment_key))"); err != nil {
		t.Fatal(err)
	}
	ctx := contract.ContextWithTenant(t.Context(), "north")
	meta := &spi.CallMeta{IdempotencyKey: "payment-key", Metadata: map[string]string{"tenant": "forged"}}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if err := charge(ctx, db, meta, "order-1", 300); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	assertPayments := func(count, amount int) {
		t.Helper()
		var n, cents int
		if err := db.QueryRow("SELECT COUNT(*),sum(cents) FROM payments").Scan(&n, &cents); err != nil {
			t.Fatal(err)
		}
		if n != count || cents != amount {
			t.Fatalf("duplicate payment replay: %d rows, %d cents", n, cents)
		}
	}
	assertPayments(1, 300)
	var tenant, key string
	if err := db.QueryRow("SELECT tenant,payment_key FROM payments").Scan(&tenant, &key); err != nil || tenant != "north" || key != meta.IdempotencyKey {
		t.Fatalf("stored tenant and key: %q %q %v", tenant, key, err)
	}
	for _, err := range []error{charge(ctx, db, meta, "order-1", 301), charge(ctx, db, meta, "order-2", 300)} {
		if _, status := contract.ResolveError(err, nil); status != 409 {
			t.Fatalf("same key with another payload: %v", err)
		}
	}
	for _, bad := range []struct {
		ctx  context.Context
		meta *spi.CallMeta
	}{{ctx, nil}, {ctx, &spi.CallMeta{}}, {t.Context(), meta}} {
		if err := charge(bad.ctx, db, bad.meta, "order-1", 300); err == nil {
			t.Fatal("unscoped payment accepted")
		}
	}
	assertPayments(1, 300)
	if err := charge(contract.ContextWithTenant(ctx, "south"), db, meta, "order-1", 100); err != nil {
		t.Fatal(err)
	}
	if err := charge(ctx, db, &spi.CallMeta{IdempotencyKey: "another-payment"}, "order-2", 50); err != nil {
		t.Fatal(err)
	}
	assertPayments(3, 450)
}
