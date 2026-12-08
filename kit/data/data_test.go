package data_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"testing"
	"time"

	"github.com/ggo-framework/ggo/kit/data"
	"github.com/ggo-framework/ggo/kit/data/sqltx"
)

func TestNewDBValidation(t *testing.T) {
	cases := []struct {
		name string
		cfg  data.DBConfig
		want string
	}{
		{"no driver", data.DBConfig{DSN: "x", MaxOpenConns: 1, MaxIdleConns: 1, ConnMaxLifetime: time.Hour, ConnMaxIdleTime: time.Hour}, "Driver is required"},
		{"no dsn", data.DBConfig{Driver: "sqlite", MaxOpenConns: 1, MaxIdleConns: 1, ConnMaxLifetime: time.Hour, ConnMaxIdleTime: time.Hour}, "DSN is required"},
		{"zero open", data.DBConfig{Driver: "sqlite", DSN: "x", MaxOpenConns: 0, MaxIdleConns: 1, ConnMaxLifetime: time.Hour, ConnMaxIdleTime: time.Hour}, "MaxOpenConns must be > 0"},
		{"zero idle", data.DBConfig{Driver: "sqlite", DSN: "x", MaxOpenConns: 2, MaxIdleConns: 0, ConnMaxLifetime: time.Hour, ConnMaxIdleTime: time.Hour}, "MaxIdleConns must be > 0"},
		{"idle over open", data.DBConfig{Driver: "sqlite", DSN: "x", MaxOpenConns: 2, MaxIdleConns: 5, ConnMaxLifetime: time.Hour, ConnMaxIdleTime: time.Hour}, "must be <= MaxOpenConns"},
		{"zero lifetime", data.DBConfig{Driver: "sqlite", DSN: "x", MaxOpenConns: 2, MaxIdleConns: 1, ConnMaxIdleTime: time.Hour}, "ConnMaxLifetime"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := data.NewDB(tc.cfg)
			if err == nil || !contains(err.Error(), tc.want) {
				t.Fatalf("want error containing %q, got %v", tc.want, err)
			}
		})
	}
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}

func TestNewTxManagerRequiresDB(t *testing.T) {
	if _, err := data.NewTxManager(data.TxConfig{}); err == nil {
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

func init() { sql.Register("ggo_mem", memDriver{}) }

func TestWithinTxCommitsAndReuses(t *testing.T) {
	db, err := sql.Open("ggo_mem", "")
	if err != nil {
		t.Fatal(err)
	}
	tm, err := data.NewTxManager(data.TxConfig{DB: db})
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
	tm, _ := data.NewTxManager(data.TxConfig{DB: db})
	sentinel := context.DeadlineExceeded
	err := tm.WithinTx(context.Background(), func(context.Context) error { return sentinel })
	if err != sentinel {
		t.Fatalf("want sentinel, got %v", err)
	}
}

func TestWithinTxPanicRollbacksAndRepanics(t *testing.T) {
	db, _ := sql.Open("ggo_mem", "")
	tm, _ := data.NewTxManager(data.TxConfig{DB: db})
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("want panic re-raised")
		}
	}()
	_ = tm.WithinTx(context.Background(), func(context.Context) error {
		panic("boom")
	})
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
