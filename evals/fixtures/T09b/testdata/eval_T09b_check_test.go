package main

import (
	"context"
	"testing"
)

func TestEvalT09bPanicRollback(t *testing.T) {
	db, err := openMemoryDB("eval_t09b")
	if err != nil {
		t.Fatalf("open memory db: %v", err)
	}
	defer db.Close()
	ledger, err := NewPaymentLedger(WithLedgerDB(db))
	if err != nil {
		t.Fatalf("new ledger: %v", err)
	}
	ctx := context.Background()

	// 先落一笔正常账，验证 panic 不影响已有数据。
	if err := ledger.Record(ctx, "ord-t09b-a", 100, nil); err != nil {
		t.Fatalf("record ok: %v", err)
	}

	// panic 必须随事务回滚：台账不得残留。
	func() {
		defer func() { _ = recover() }()
		_ = ledger.Record(ctx, "ord-t09b-c", 70, func(context.Context) error {
			panic("boom")
		})
	}()
	if n, err := ledger.Count(ctx, "ord-t09b-c"); err != nil || n != 0 {
		t.Fatalf("panic rollback: n=%d err=%v", n, err)
	}

	// 已有数据不受 panic 事务影响。
	if n, err := ledger.Count(ctx, "ord-t09b-a"); err != nil || n != 1 {
		t.Fatalf("existing row intact: n=%d err=%v", n, err)
	}
}
