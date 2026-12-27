package main

import (
	"context"
	"errors"
	"testing"
)

func TestEvalT09aTxRollback(t *testing.T) {
	db, err := openMemoryDB("eval_t09a")
	if err != nil {
		t.Fatalf("open memory db: %v", err)
	}
	defer db.Close()
	ledger, err := NewPaymentLedger(WithLedgerDB(db))
	if err != nil {
		t.Fatalf("new ledger: %v", err)
	}
	ctx := context.Background()

	// 正常记账：恰好一行。
	if err := ledger.Record(ctx, "ord-t09a-a", 100, nil); err != nil {
		t.Fatalf("record ok: %v", err)
	}
	if n, err := ledger.Count(ctx, "ord-t09a-a"); err != nil || n != 1 {
		t.Fatalf("count after ok: n=%d err=%v", n, err)
	}

	// 注入失败：台账必须随事务回滚。
	if err := ledger.Record(ctx, "ord-t09a-b", 50, func(context.Context) error {
		return errors.New("boom")
	}); err == nil {
		t.Fatalf("injected failure must surface")
	}
	if n, err := ledger.Count(ctx, "ord-t09a-b"); err != nil || n != 0 {
		t.Fatalf("rollback ledger: n=%d err=%v", n, err)
	}

	// 主键冲突：第二笔失败且不得影响第一笔。
	if err := ledger.Record(ctx, "ord-t09a-a", 100, nil); err == nil {
		t.Fatalf("duplicate insert must fail")
	}
	if n, _ := ledger.Count(ctx, "ord-t09a-a"); n != 1 {
		t.Fatalf("duplicate rollback: n=%d", n)
	}
}
