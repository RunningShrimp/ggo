package data_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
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

type recordState struct {
	mu             sync.Mutex
	execs          []string
	execCtxErrs    []error
	rollbackDelay  atomic.Int64
	commitCalled   atomic.Bool
	rollbackCalled atomic.Bool
	rollbackDone   atomic.Bool
	awaitDoneWon   atomic.Bool
	rollbackDoneCh chan struct{}
	doneOnce       sync.Once
}

func newRecordState() *recordState {
	return &recordState{rollbackDoneCh: make(chan struct{})}
}

func (s *recordState) markRollbackDone() {
	s.rollbackDone.Store(true)
	s.doneOnce.Do(func() { close(s.rollbackDoneCh) })
}

func (s *recordState) snapshot() ([]string, []error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.execs...), append([]error(nil), s.execCtxErrs...)
}

type recordConnector struct {
	state *recordState
}

func (c recordConnector) Connect(context.Context) (driver.Conn, error) {
	return &recordConn{state: c.state}, nil
}

func (c recordConnector) Driver() driver.Driver { return recordDriver{} }

type recordDriver struct{}

func (recordDriver) Open(string) (driver.Conn, error) {
	return nil, errors.New("not supported")
}

type recordConn struct {
	state *recordState
}

func (c *recordConn) Prepare(q string) (driver.Stmt, error) { return memStmt{q}, nil }
func (c *recordConn) Close() error                          { return nil }
func (c *recordConn) Begin() (driver.Tx, error)             { return &recordTx{state: c.state}, nil }
func (c *recordConn) ExecContext(ctx context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.state.mu.Lock()
	c.state.execs = append(c.state.execs, query)
	c.state.execCtxErrs = append(c.state.execCtxErrs, ctx.Err())
	c.state.mu.Unlock()
	return memResult{}, nil
}

type recordTx struct {
	state *recordState
}

func (tx *recordTx) Commit() error {
	tx.state.commitCalled.Store(true)
	return nil
}

func (tx *recordTx) Rollback() error {
	if isAwaitDoneCaller() {
		tx.state.awaitDoneWon.Store(true)
	}
	tx.state.rollbackCalled.Store(true)
	if d := time.Duration(tx.state.rollbackDelay.Load()); d > 0 {
		time.Sleep(d)
	}
	tx.state.markRollbackDone()
	return nil
}

func isAwaitDoneCaller() bool {
	var pcs [16]uintptr
	n := runtime.Callers(2, pcs[:])
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		if strings.Contains(f.Function, "(*Tx).awaitDone") {
			return true
		}
		if !more {
			return false
		}
	}
}

func TestSavepointPanicRollbackAndCanceledCtx(t *testing.T) {
	newTM := func(t *testing.T) (*sql.DB, data.TxManager, *recordState) {
		t.Helper()
		state := newRecordState()
		db := sql.OpenDB(recordConnector{state: state})
		t.Cleanup(func() { _ = db.Close() })
		tm, err := data.NewTxManager(data.WithDB(db), data.WithCommitTimeout(2*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		return db, tm, state
	}

	t.Run("savepoint panic rolls back sub-tx and outer commits", func(t *testing.T) {
		db, tm, state := newTM(t)
		err := tm.WithinTx(context.Background(), func(ctx context.Context) error {
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				_ = tm.WithinTx(ctx, func(context.Context) error {
					panic("sp-boom")
				}, data.WithSavepoint())
			}()
			if recovered != "sp-boom" {
				t.Fatalf("want panic value %q, got %v", "sp-boom", recovered)
			}
			// 外层事务继续正常返回并提交。
			return nil
		})
		if err != nil {
			t.Fatalf("outer tx should commit after recovered savepoint panic: %v", err)
		}
		if !state.commitCalled.Load() || state.rollbackCalled.Load() {
			t.Fatalf("want outer commit without rollback: commit=%v rollback=%v",
				state.commitCalled.Load(), state.rollbackCalled.Load())
		}
		execs, _ := state.snapshot()
		var hasSP, hasRB bool
		for _, q := range execs {
			if strings.HasPrefix(q, "SAVEPOINT ggo_sp_") {
				hasSP = true
			}
			if strings.HasPrefix(q, "ROLLBACK TO SAVEPOINT ggo_sp_") {
				hasRB = true
			}
		}
		if !hasSP || !hasRB {
			t.Fatalf("expected SAVEPOINT and ROLLBACK TO SAVEPOINT, got SQL: %v", execs)
		}
		if n := db.Stats().InUse; n != 0 {
			t.Fatalf("InUse=%d after commit", n)
		}
	})

	t.Run("savepoint success uses RELEASE SAVEPOINT", func(t *testing.T) {
		_, tm, state := newTM(t)
		err := tm.WithinTx(context.Background(), func(ctx context.Context) error {
			return tm.WithinTx(ctx, func(context.Context) error {
				return nil
			}, data.WithSavepoint())
		})
		if err != nil {
			t.Fatalf("WithinTx: %v", err)
		}
		execs, _ := state.snapshot()
		var hasRel bool
		for _, q := range execs {
			if strings.HasPrefix(q, "RELEASE SAVEPOINT ggo_sp_") {
				hasRel = true
			}
		}
		if !hasRel {
			t.Fatalf("expected RELEASE SAVEPOINT, got SQL: %v", execs)
		}
	})

	t.Run("savepoint error with canceled ctx uses WithoutCancel", func(t *testing.T) {
		_, tm, state := newTM(t)
		sentinel := errors.New("sp-err")
		err := tm.WithinTx(context.Background(), func(txCtx context.Context) error {
			innerCtx, cancel := context.WithCancel(txCtx)
			innerErr := tm.WithinTx(innerCtx, func(context.Context) error {
				cancel()
				return sentinel
			}, data.WithSavepoint())
			if !errors.Is(innerErr, sentinel) {
				t.Fatalf("inner err = %v, want %v", innerErr, sentinel)
			}
			return innerErr
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("outer err = %v, want %v", err, sentinel)
		}
		execs, ctxErrs := state.snapshot()
		var found bool
		for i, q := range execs {
			if strings.HasPrefix(q, "ROLLBACK TO SAVEPOINT ggo_sp_") {
				found = true
				if ctxErrs[i] != nil {
					t.Fatalf("savepoint rollback received canceled ctx: %v", ctxErrs[i])
				}
			}
		}
		if !found {
			t.Fatalf("expected ROLLBACK TO SAVEPOINT, got SQL: %v", execs)
		}
	})

	t.Run("savepoint panic with canceled ctx uses WithoutCancel", func(t *testing.T) {
		_, tm, state := newTM(t)
		err := tm.WithinTx(context.Background(), func(txCtx context.Context) error {
			innerCtx, cancel := context.WithCancel(txCtx)
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				_ = tm.WithinTx(innerCtx, func(context.Context) error {
					cancel()
					panic("sp-cancel-boom")
				}, data.WithSavepoint())
			}()
			if recovered != "sp-cancel-boom" {
				t.Fatalf("want panic value %q, got %v", "sp-cancel-boom", recovered)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("outer tx should commit: %v", err)
		}
		execs, ctxErrs := state.snapshot()
		var found bool
		for i, q := range execs {
			if strings.HasPrefix(q, "ROLLBACK TO SAVEPOINT ggo_sp_") {
				found = true
				if ctxErrs[i] != nil {
					t.Fatalf("savepoint panic rollback received canceled ctx: %v", ctxErrs[i])
				}
			}
		}
		if !found {
			t.Fatalf("expected ROLLBACK TO SAVEPOINT, got SQL: %v", execs)
		}
	})

	t.Run("outer tx rollback completes despite canceled ctx", func(t *testing.T) {
		_, tm, state := newTM(t)
		state.rollbackDelay.Store(int64(50 * time.Millisecond))
		sentinel := errors.New("outer-err")
		ctx, cancel := context.WithCancel(context.Background())
		err := tm.WithinTx(ctx, func(context.Context) error {
			cancel()
			return sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("want sentinel, got %v", err)
		}
		if errors.Is(err, context.Canceled) {
			t.Fatalf("rollback aborted due to caller ctx cancel: %v", err)
		}
		// 若未被 database/sql awaitDone 抢先标记完成，WithinTx 必须等待 tx.Rollback 完毕。
		if !errors.Is(err, sql.ErrTxDone) && !state.rollbackDone.Load() {
			t.Fatal("tx.Rollback did not finish before WithinTx returned")
		}
		select {
		case <-state.rollbackDoneCh:
		case <-time.After(time.Second):
			t.Fatal("rollback did not complete")
		}
	})

	t.Run("outer tx panic rollback completes despite canceled ctx", func(t *testing.T) {
		// database/sql.(*Tx).awaitDone() races WithinTx's tx.Rollback() whenever the
		// outer BeginTx ctx is canceled inside fn. Retry briefly so we deterministically
		// exercise the WithinTx wait path (!awaitDoneWon) and prove it waits for rollback
		// to finish before re-panicking instead of aborting on <-ctx.Done().
		const maxAttempts = 20
		verifiedWithinTxWait := false
		for attempt := range maxAttempts {
			_, tm, state := newTM(t)
			state.rollbackDelay.Store(int64(50 * time.Millisecond))
			ctx, cancel := context.WithCancel(context.Background())
			var recovered any
			func() {
				defer func() { recovered = recover() }()
				_ = tm.WithinTx(ctx, func(context.Context) error {
					cancel()
					panic("outer-cancel-boom")
				})
			}()
			if recovered != "outer-cancel-boom" {
				t.Fatalf("attempt %d: want panic value %q, got %v", attempt, "outer-cancel-boom", recovered)
			}
			// Sample rollbackDone immediately after WithinTx returns (before waiting on rollbackDoneCh).
			doneOnReturn := state.rollbackDone.Load()
			select {
			case <-state.rollbackDoneCh:
			case <-time.After(time.Second):
				t.Fatalf("attempt %d: tx.Rollback on panic did not complete", attempt)
			}
			if !state.rollbackCalled.Load() {
				t.Fatalf("attempt %d: expected tx.Rollback to be called on panic", attempt)
			}
			if state.awaitDoneWon.Load() {
				t.Logf("attempt %d: database/sql (*Tx).awaitDone won the rollback race", attempt)
				continue
			}
			if !doneOnReturn {
				t.Fatalf("attempt %d: WithinTx returned before tx.Rollback completed (canceled ctx aborted wait?)", attempt)
			}
			verifiedWithinTxWait = true
			break
		}
		if !verifiedWithinTxWait {
			t.Logf("all %d attempts were won by database/sql (*Tx).awaitDone", maxAttempts)
		}
	})
}
