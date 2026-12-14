package main

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/RunningShrimp/ggo/kit/data"
	"github.com/RunningShrimp/ggo/kit/data/sqltx"
)

// TestTxPanicRollback 用业务示例已有的真实 SQLite 驱动（modernc）固化事务
// panic 清理（P5-01）：原 panic 保留、调用方取消前连接归还、事务外读回无残留。
func TestTxPanicRollback(t *testing.T) {
	bundle, err := openDB(filepath.Join(t.TempDir(), "tx-panic.db"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = bundle.Stop.OnStop(context.Background()) })
	if _, err := bundle.DB.ExecContext(context.Background(),
		"CREATE TABLE IF NOT EXISTS tx_probe (id INTEGER PRIMARY KEY, v TEXT)"); err != nil {
		t.Fatalf("create table: %v", err)
	}
	tm, err := data.NewTxManager(data.WithDB(bundle.DB))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// 对照：正常提交一行，证明同一插入语句在该驱动上生效。
	if err := tm.WithinTx(ctx, func(ctx context.Context) error {
		_, err := sqltx.Executor(ctx, bundle.DB).ExecContext(ctx, "INSERT INTO tx_probe (v) VALUES ('committed')")
		return err
	}); err != nil {
		t.Fatalf("control commit: %v", err)
	}

	// panic 路径：事务内写入后 panic。
	got := func() (r any) {
		defer func() { r = recover() }()
		_ = tm.WithinTx(ctx, func(ctx context.Context) error {
			if _, err := sqltx.Executor(ctx, bundle.DB).ExecContext(ctx, "INSERT INTO tx_probe (v) VALUES ('leaked')"); err != nil {
				return err
			}
			panic("tx-boom")
		})
		return nil
	}()
	if got != "tx-boom" {
		t.Fatalf("want original panic value %q, got %v", "tx-boom", got)
	}

	// 取消前连接归还（事务创建者清理，不依赖 ctx cancel）。
	if n := bundle.DB.Stats().InUse; n != 0 {
		t.Fatalf("before cancel: InUse=%d", n)
	}

	// 事务外真实行数读回：panic 事务零残留，对照提交恰一行。
	var leaked, committed int64
	if err := bundle.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM tx_probe WHERE v='leaked'").Scan(&leaked); err != nil {
		t.Fatalf("count leaked: %v", err)
	}
	if err := bundle.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM tx_probe WHERE v='committed'").Scan(&committed); err != nil {
		t.Fatalf("count committed: %v", err)
	}
	if leaked != 0 || committed != 1 {
		t.Fatalf("want leaked=0 committed=1, got leaked=%d committed=%d", leaked, committed)
	}
}
