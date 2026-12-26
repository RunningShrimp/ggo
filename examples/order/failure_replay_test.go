package main

// R5 本地故障回放（docs/roadmap-phase-6.md）：调用方取消写入与支付后取消重放两例。
// 事务语义三例（返回错误/panic/提交后队列满）在 examples/orderkit。合成身份 +
// 临时 SQLite + 内存订单仓，无外部写入；单例时限 5 秒。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/data"
	"github.com/RunningShrimp/ggo/kit/data/sqltx"
	_ "modernc.org/sqlite"
)

const replaySchema = "CREATE TABLE IF NOT EXISTS accounts (id TEXT PRIMARY KEY, balance INTEGER NOT NULL)"

// replayLedger 打开临时 SQLite 账本（alice=100）并绑定 TxManager。
func replayLedger(t *testing.T) (spi.TxManager, *sql.DB) {
	t.Helper()
	bundle, err := data.NewDB(
		context.Background(),
		data.WithDriver("sqlite"),
		data.WithDSN("file:"+filepath.Join(t.TempDir(), "ledger.db")+"?_pragma=busy_timeout(10000)"),
		data.WithMaxOpenConns(2),
		data.WithMaxIdleConns(2),
		data.WithConnMaxLifetime(time.Minute),
		data.WithConnMaxIdleTime(30*time.Second),
	)
	if err != nil {
		t.Fatalf("open ledger: %v", err)
	}
	t.Cleanup(func() { _ = bundle.OnStop(context.Background()) })
	if _, err := bundle.SQL().ExecContext(context.Background(), replaySchema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	if _, err := bundle.SQL().ExecContext(context.Background(), "INSERT INTO accounts (id, balance) VALUES (?, ?)", "alice", 100); err != nil {
		t.Fatalf("seed: %v", err)
	}
	txm, err := data.NewTxManager(data.WithDB(bundle.SQL()))
	if err != nil {
		t.Fatalf("tx manager: %v", err)
	}
	return txm, bundle.SQL()
}

func replayBalance(t *testing.T, db *sql.DB, id string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(), "SELECT balance FROM accounts WHERE id = ?", id).Scan(&n); err != nil {
		t.Fatalf("balance %s: %v", id, err)
	}
	return n
}

// TestFailureReplay 回放 R5 五类故障中的两例；count=3 轮次由验收命令提供。
func TestFailureReplay(t *testing.T) {
	t.Run("cancelled pending write adds nothing within deadline", func(t *testing.T) {
		txm, db := replayLedger(t)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		writeCtx, kill := context.WithCancel(ctx)
		kill() // 确定信号：写请求在执行前被调用方取消
		start := time.Now()
		err := txm.WithinTx(ctx, func(ctx context.Context) error {
			if err := writeCtx.Err(); err != nil {
				return fmt.Errorf("pending write: %w", err)
			}
			ex := sqltx.Executor(ctx, db)
			_, err := ex.ExecContext(writeCtx, "UPDATE accounts SET balance = balance - 10 WHERE id = ?", "alice")
			return err
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if elapsed := time.Since(start); elapsed >= 5*time.Second {
			t.Fatalf("case took %s, want within the 5s deadline", elapsed)
		}
		if got := replayBalance(t, db, "alice"); got != 100 {
			t.Fatalf("alice = %d, want no new write", got)
		}
	})

	t.Run("paid order replayed cancel stays paid", func(t *testing.T) {
		repo, ta := matrixApp(t)
		ta.Post("/v1/orders/ord-000001/pay").AsUser("alice", "order:pay").Do().AssertStatus(200)
		ta.Post("/v1/orders/ord-000001/cancel").AsUser("alice", "order:cancel").Do().
			AssertStatus(409).AssertErrorCode("ORDER_STATE_INVALID")
		ta.Get("/v1/orders/ord-000001").AsUser("alice", "order:create", "order:pay", "order:cancel").Do().
			AssertStatus(200).AssertJSONPath("status", "paid")
		if o, ok := repo.Get("ord-000001"); !ok || o.Status != "paid" {
			t.Fatalf("order status = %q (ok=%v), want paid", o.Status, ok)
		}
	})
}
