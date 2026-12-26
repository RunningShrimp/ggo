package main

// R5 本地故障回放（docs/roadmap-phase-6.md）：五类故障中的事务语义三例在本包回放，
// 调用方取消与支付后取消在 examples/order。合成身份 + 临时 SQLite + 内存队列，
// 无外部写入；每个用例用确定性失败信号驱动，单例时限 5 秒。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/data"
	"github.com/RunningShrimp/ggo/kit/data/sqltx"
	"github.com/RunningShrimp/ggo/kit/jobs"
	_ "modernc.org/sqlite"
)

var errDeclined = errors.New("declined by replay fixture")

const seedSchema = "CREATE TABLE IF NOT EXISTS accounts (id TEXT PRIMARY KEY, balance INTEGER NOT NULL)"

// replayLedger 打开临时 SQLite 账本（alice=100, bob=0）并绑定 TxManager。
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
	if _, err := bundle.SQL().ExecContext(context.Background(), seedSchema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	for _, row := range [][2]any{{"alice", 100}, {"bob", 0}} {
		if _, err := bundle.SQL().ExecContext(context.Background(), "INSERT INTO accounts (id, balance) VALUES (?, ?)", row[0], row[1]); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	txm, err := data.NewTxManager(data.WithDB(bundle.SQL()))
	if err != nil {
		t.Fatalf("tx manager: %v", err)
	}
	return txm, bundle.SQL()
}

func balance(t *testing.T, db *sql.DB, id string) int {
	t.Helper()
	var n int
	if err := db.QueryRowContext(context.Background(), "SELECT balance FROM accounts WHERE id = ?", id).Scan(&n); err != nil {
		t.Fatalf("balance %s: %v", id, err)
	}
	return n
}

// TestFailureReplay 回放 R5 五类故障中的事务三例；count=3 轮次由验收命令提供。
func TestFailureReplay(t *testing.T) {
	const deadline = 5 * time.Second

	t.Run("tx error rolls back and locates the operation", func(t *testing.T) {
		txm, db := replayLedger(t)
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		defer cancel()
		err := txm.WithinTx(ctx, func(ctx context.Context) error {
			ex := sqltx.Executor(ctx, db)
			if _, err := ex.ExecContext(ctx, "UPDATE accounts SET balance = balance - 30 WHERE id = ?", "alice"); err != nil {
				return err
			}
			if _, err := ex.ExecContext(ctx, "UPDATE accounts SET balance = balance + 30 WHERE id = ?", "bob"); err != nil {
				return err
			}
			return fmt.Errorf("credit bob: %w", errDeclined)
		})
		if !errors.Is(err, errDeclined) {
			t.Fatalf("err = %v, want declined sentinel", err)
		}
		if got := err.Error(); !strings.Contains(got, "credit bob") {
			t.Fatalf("err %q does not locate the failing operation", got)
		}
		if got := balance(t, db, "alice"); got != 100 {
			t.Fatalf("alice = %d, want unchanged 100", got)
		}
		if got := balance(t, db, "bob"); got != 0 {
			t.Fatalf("bob = %d, want unchanged 0", got)
		}
	})

	t.Run("tx panic rolls back and repanics", func(t *testing.T) {
		txm, db := replayLedger(t)
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		defer cancel()
		var re any
		func() {
			defer func() { re = recover() }()
			_ = txm.WithinTx(ctx, func(ctx context.Context) error {
				ex := sqltx.Executor(ctx, db)
				_, _ = ex.ExecContext(ctx, "UPDATE accounts SET balance = balance - 30 WHERE id = ?", "alice")
				_, _ = ex.ExecContext(ctx, "UPDATE accounts SET balance = balance + 30 WHERE id = ?", "bob")
				panic("replay-boom")
			})
		}()
		if re != "replay-boom" {
			t.Fatalf("recover = %v, want original panic value", re)
		}
		if got := balance(t, db, "alice"); got != 100 {
			t.Fatalf("alice = %d, want unchanged 100", got)
		}
		if got := balance(t, db, "bob"); got != 0 {
			t.Fatalf("bob = %d, want unchanged 0", got)
		}
	})

	t.Run("commit then queue full reports enqueue failure without retry", func(t *testing.T) {
		txm, db := replayLedger(t)
		worker, err := jobs.NewPool(jobs.WithConcurrency(1), jobs.WithQueueSize(1))
		if err != nil {
			t.Fatalf("worker: %v", err)
		}
		if err := worker.Register("ledger.event", func(ctx context.Context, j jobs.Job) error { return nil }); err != nil {
			t.Fatalf("register: %v", err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), deadline)
		defer cancel()
		// 消费者未启动（不调 OnStart）：缓冲容量 1 先被占满，之后每次入队确定性地返回 ErrQueueFull。
		if err := worker.Enqueue(ctx, jobs.Job{Type: "ledger.event"}); err != nil {
			t.Fatalf("filler enqueue: %v", err)
		}
		charge := func() error {
			err := txm.WithinTx(ctx, func(ctx context.Context) error {
				ex := sqltx.Executor(ctx, db)
				_, err := ex.ExecContext(ctx, "UPDATE accounts SET balance = balance - 10 WHERE id = ?", "alice")
				return err
			})
			if err != nil {
				return err
			}
			if err := worker.Enqueue(ctx, jobs.Job{Type: "ledger.event"}); err != nil {
				return fmt.Errorf("enqueue after commit: %w", err)
			}
			return nil
		}
		err = charge()
		if !errors.Is(err, jobs.ErrQueueFull) {
			t.Fatalf("err = %v, want ErrQueueFull", err)
		}
		if got := balance(t, db, "alice"); got != 90 {
			t.Fatalf("alice = %d, want exactly one committed debit of 10", got)
		}
	})
}
