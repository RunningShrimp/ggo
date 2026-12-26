package data_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/kit/data"
	"github.com/RunningShrimp/ggo/kit/data/sqltx"
)

func TestNewDBValidation(t *testing.T) {
	cases := []struct {
		name string
		opts []data.DBOption
		want string
	}{
		{"no driver", []data.DBOption{data.WithDSN("x"), data.WithMaxOpenConns(1), data.WithMaxIdleConns(1), data.WithConnMaxLifetime(time.Hour), data.WithConnMaxIdleTime(time.Hour)}, "Driver is required"},
		{"no dsn", []data.DBOption{data.WithDriver("sqlite"), data.WithMaxOpenConns(1), data.WithMaxIdleConns(1), data.WithConnMaxLifetime(time.Hour), data.WithConnMaxIdleTime(time.Hour)}, "DSN is required"},
		{"zero open", []data.DBOption{data.WithDriver("sqlite"), data.WithDSN("x"), data.WithMaxOpenConns(0), data.WithMaxIdleConns(1), data.WithConnMaxLifetime(time.Hour), data.WithConnMaxIdleTime(time.Hour)}, "MaxOpenConns must be > 0"},
		{"zero idle", []data.DBOption{data.WithDriver("sqlite"), data.WithDSN("x"), data.WithMaxOpenConns(2), data.WithMaxIdleConns(0), data.WithConnMaxLifetime(time.Hour), data.WithConnMaxIdleTime(time.Hour)}, "MaxIdleConns must be > 0"},
		{"idle over open", []data.DBOption{data.WithDriver("sqlite"), data.WithDSN("x"), data.WithMaxOpenConns(2), data.WithMaxIdleConns(5), data.WithConnMaxLifetime(time.Hour), data.WithConnMaxIdleTime(time.Hour)}, "must be <= MaxOpenConns"},
		{"zero lifetime", []data.DBOption{data.WithDriver("sqlite"), data.WithDSN("x"), data.WithMaxOpenConns(2), data.WithMaxIdleConns(1), data.WithConnMaxIdleTime(time.Hour)}, "ConnMaxLifetime"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := data.NewDB(tc.opts...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func TestNewTxManagerRequiresDB(t *testing.T) {
	if _, err := data.NewTxManager(); err == nil {
		t.Fatal("want error for nil DB")
	}
}

// 内存驱动（stdlib database/sql 钩子 + 极简 SQL 方言）用于事务语义测试。
type memDriver struct{}

func (memDriver) Open(string) (driver.Conn, error) { return memConn{}, nil }

// database/sql driver 最小实现
type (
	memConn   struct{}
	memStmt   struct{ q string }
	memResult struct{}
	memRows   struct{}
)

func (memConn) Prepare(q string) (driver.Stmt, error) { return memStmt{q}, nil }
func (memConn) Close() error                          { return nil }
func (memConn) Begin() (driver.Tx, error)             { return memTx{}, nil }
func (memStmt) Close() error                          { return nil }
func (memStmt) NumInput() int                         { return -1 }
func (memStmt) Exec([]driver.Value) (driver.Result, error) {
	return memResult{}, nil
}
func (memStmt) Query([]driver.Value) (driver.Rows, error) { return memRows{}, nil }
func (memResult) LastInsertId() (int64, error)            { return 0, nil }
func (memResult) RowsAffected() (int64, error)            { return 1, nil }
func (memRows) Columns() []string                         { return []string{"v"} }
func (memRows) Close() error                              { return nil }
func (memRows) Next([]driver.Value) error                 { return ioEOF }

type memTx struct{}

func (memTx) Commit() error   { return nil }
func (memTx) Rollback() error { return nil }

var ioEOF = errEOF{}

type errEOF struct{}

func (errEOF) Error() string { return "no rows" }

func init() { sql.Register("ggo_mem", memDriver{}) } // ggo:allow GGO003 — test-only in-memory stub driver

func TestWithinTxCommitsAndReuses(t *testing.T) {
	db, err := sql.Open("ggo_mem", "")
	if err != nil {
		t.Fatal(err)
	}
	tm, err := data.NewTxManager(data.WithDB(db))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	called := 0
	inner := 0
	err = tm.WithinTx(ctx, func(ctx context.Context) error {
		called++
		if sqltx.Current(ctx) == nil {
			t.Fatal("outer: want tx in ctx")
		}
		// 外层事务必须复用（同一 tx）
		return tm.WithinTx(ctx, func(ctx context.Context) error {
			inner++
			if sqltx.Current(ctx) == nil {
				t.Fatal("inner: want tx in ctx")
			}
			return nil
		})
	})
	if err != nil {
		t.Fatal(err)
	}
	if called != 1 || inner != 1 {
		t.Fatalf("called=%d inner=%d", called, inner)
	}
}

func TestWithinTxRollbackOnError(t *testing.T) {
	db, _ := sql.Open("ggo_mem", "")
	tm, _ := data.NewTxManager(data.WithDB(db))
	sentinel := context.DeadlineExceeded
	err := tm.WithinTx(context.Background(), func(context.Context) error { return sentinel })
	if err != sentinel {
		t.Fatalf("want sentinel, got %v", err)
	}
}

func TestWithinTxPanicRollbacksAndRepanics(t *testing.T) {
	db, _ := sql.Open("ggo_mem", "")
	tm, _ := data.NewTxManager(data.WithDB(db))
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("want panic re-raised")
		}
	}()
	_ = tm.WithinTx(context.Background(), func(context.Context) error {
		panic("boom")
	})
}

// TestPanicCleanup 固化事务 panic 清理契约（P5-01）：事务创建者回滚并归还
// 连接、保留原 panic 值、不依赖调用方取消；覆盖顶层 panic、保存点内 panic
// 与保存点 error 边界。
func TestPanicCleanup(t *testing.T) {
	db, err := sql.Open("ggo_mem", "")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tm, err := data.NewTxManager(data.WithDB(db))
	if err != nil {
		t.Fatal(err)
	}

	// 顶层 panic：原值上抛，连接在取消前归还。
	got := func() (r any) {
		defer func() { r = recover() }()
		_ = tm.WithinTx(context.Background(), func(context.Context) error { panic("boom") })
		return nil
	}()
	if got != "boom" {
		t.Fatalf("want original panic value %q, got %v", "boom", got)
	}
	if n := db.Stats().InUse; n != 0 {
		t.Fatalf("after top-level panic: InUse=%d", n)
	}

	// 保存点内 panic：panic 穿透保存点分支，由事务创建者清理。
	got = func() (r any) {
		defer func() { r = recover() }()
		_ = tm.WithinTx(context.Background(), func(ctx context.Context) error {
			return tm.WithinTx(ctx, func(context.Context) error { panic("nested-boom") }, data.WithSavepoint())
		})
		return nil
	}()
	if got != "nested-boom" {
		t.Fatalf("want original nested panic value %q, got %v", "nested-boom", got)
	}
	if n := db.Stats().InUse; n != 0 {
		t.Fatalf("after nested panic: InUse=%d", n)
	}

	// 保存点 error 边界：内层回滚到保存点，外层继续提交且不残留占用。
	sentinel := context.DeadlineExceeded
	err = tm.WithinTx(context.Background(), func(ctx context.Context) error {
		if err := tm.WithinTx(ctx, func(context.Context) error { return sentinel }, data.WithSavepoint()); !errors.Is(err, sentinel) {
			t.Fatalf("inner want sentinel, got %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("outer after savepoint rollback: %v", err)
	}
	if n := db.Stats().InUse; n != 0 {
		t.Fatalf("after savepoint boundary: InUse=%d", n)
	}
}

func TestExecutorFallback(t *testing.T) {
	db, _ := sql.Open("ggo_mem", "")
	ctx := context.Background()
	if sqltx.Current(ctx) != nil {
		t.Fatal("want nil tx outside transaction")
	}
	if sqltx.Executor(ctx, db) == nil {
		t.Fatal("want db fallback executor")
	}
}

func TestTransactionBoundToPool(t *testing.T) {
	open := func() *sql.DB {
		db, err := sql.Open("ggo_mem", "")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return db
	}
	a, b := open(), open()
	outer, _ := data.NewTxManager(data.WithDB(a))
	other, _ := data.NewTxManager(data.WithDB(b))
	err := outer.WithinTx(t.Context(), func(ctx context.Context) error {
		if sqltx.Executor(ctx, a) != sqltx.Current(ctx) {
			t.Error("same pool lost its transaction")
		}
		if sqltx.Executor(ctx, nil) != sqltx.Current(ctx) {
			t.Error("transaction lookup without a fallback pool lost its transaction")
		}
		if sqltx.Executor(ctx, b) != b {
			t.Error("unrelated pool inherited the transaction")
		}
		return other.WithinTx(ctx, func(context.Context) error {
			t.Error("cross-pool nested transaction executed")
			return nil
		})
	})
	if err == nil {
		t.Error("expected cross-pool error")
	}
}
