package main

import (
	"context"
	"errors"
	"testing"
)

func TestEvalT09TxRollback(t *testing.T) {
	db, err := openMemoryDB("eval_t09")
	if err != nil {
		t.Fatalf("open memory db: %v", err)
	}
	defer db.Close()
	ledger, err := NewPaymentLedger(db)
	if err != nil {
		t.Fatalf("new ledger: %v", err)
	}
	ctx := context.Background()

	// 正常记账：恰好一行。
	if err := ledger.Record(ctx, "ord-t09-a", 100, nil); err != nil {
		t.Fatalf("record ok: %v", err)
	}
	if n, err := ledger.Count(ctx, "ord-t09-a"); err != nil || n != 1 {
		t.Fatalf("count after ok: n=%d err=%v", n, err)
	}

	// 注入失败：台账必须随事务回滚。
	if err := ledger.Record(ctx, "ord-t09-b", 50, func(context.Context) error {
		return errors.New("boom")
	}); err == nil {
		t.Fatalf("injected failure must surface")
	}
	if n, err := ledger.Count(ctx, "ord-t09-b"); err != nil || n != 0 {
		t.Fatalf("rollback ledger: n=%d err=%v", n, err)
	}

	// 主键冲突：第二笔失败且不得影响第一笔。
	if err := ledger.Record(ctx, "ord-t09-a", 100, nil); err == nil {
		t.Fatalf("duplicate insert must fail")
	}
	if n, _ := ledger.Count(ctx, "ord-t09-a"); n != 1 {
		t.Fatalf("duplicate rollback: n=%d", n)
	}

	// panic 同样回滚（事务契约覆盖 panic 路径）。
	func() {
		defer func() { _ = recover() }()
		_ = ledger.Record(ctx, "ord-t09-c", 70, func(context.Context) error {
			panic("boom")
		})
	}()
	if n, err := ledger.Count(ctx, "ord-t09-c"); err != nil || n != 0 {
		t.Fatalf("panic rollback: n=%d err=%v", n, err)
	}
}
