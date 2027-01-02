package data_test

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/data"
	"github.com/RunningShrimp/ggo/kit/data/sqltx"
)

type memState struct {
	mu        sync.Mutex
	stmts     []string
	lastIso   driver.IsolationLevel
	commits   int
	rollbacks int
	pingErr   error
	rbErr     error
	relErr    error
	closed    bool
}

func init() { sql.Register("ggo_mem_v5", memDriver{stubs: &sync.Map{}}) } // ggo:allow GGO003 — test-only in-memory stub driver

func newStub(t *testing.T, name string) *memState {
	t.Helper()
	db, err := sql.Open("ggo_mem_v5", name)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	drv := db.Driver().(memDriver)
	st := &memState{}
	drv.stubs.Store(name, st)
	t.Cleanup(func() { drv.stubs.Delete(name) })
	return st
}

type memDriver struct{ stubs *sync.Map }

func (d memDriver) Open(name string) (driver.Conn, error) {
	if v, ok := d.stubs.Load(name); ok {
		return &memConn{st: v.(*memState)}, nil
	}
	return &memConn{st: &memState{}}, nil
}

type memConn struct{ st *memState }

func (c *memConn) Prepare(string) (driver.Stmt, error) { return memStmt{}, nil }
func (c *memConn) Close() error {
	c.st.mu.Lock()
	c.st.closed = true
	c.st.mu.Unlock()
	return nil
}
func (c *memConn) Begin() (driver.Tx, error) {
	return c.BeginTx(context.Background(), driver.TxOptions{})
}
func (c *memConn) BeginTx(_ context.Context, opts driver.TxOptions) (driver.Tx, error) {
	c.st.mu.Lock()
	c.st.stmts = append(c.st.stmts, "BEGIN")
	c.st.lastIso = opts.Isolation
	c.st.mu.Unlock()
	return memTx{st: c.st, rbErr: c.st.rbErr}, nil
}
func (c *memConn) Ping(context.Context) error {
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	return c.st.pingErr
}
func (c *memConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.st.mu.Lock()
	c.st.stmts = append(c.st.stmts, query)
	err := error(nil)
	if strings.HasPrefix(query, "RELEASE SAVEPOINT ") && c.st.relErr != nil {
		err = c.st.relErr
		c.st.relErr = nil
	}
	c.st.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return driver.RowsAffected(1), nil
}

type memTx struct {
	st    *memState
	rbErr error
}

func (tx memTx) Commit() error {
	tx.st.mu.Lock()
	tx.st.commits++
	tx.st.mu.Unlock()
	return nil
}
func (tx memTx) Rollback() error {
	tx.st.mu.Lock()
	tx.st.rollbacks++
	err := tx.rbErr
	tx.st.mu.Unlock()
	return err
}

type memStmt struct{}

func (memStmt) Close() error                               { return nil }
func (memStmt) NumInput() int                              { return -1 }
func (memStmt) Exec([]driver.Value) (driver.Result, error) { return driver.RowsAffected(1), nil }
func (memStmt) Query([]driver.Value) (driver.Rows, error)  { return emptyRows{}, nil }

type emptyRows struct{}

func (emptyRows) Columns() []string         { return nil }
func (emptyRows) Close() error              { return nil }
func (emptyRows) Next([]driver.Value) error { return io.EOF }

func TestDBImplementsHostComponentAndFailFastPing(t *testing.T) {
	st := newStub(t, "ok")
	d, err := data.NewDB(
		context.Background(),
		data.WithDriver("ggo_mem_v5"),
		data.WithDSN("ok"),
		data.WithMaxOpenConns(4),
		data.WithMaxIdleConns(2),
		data.WithConnMaxLifetime(time.Minute),
		data.WithConnMaxIdleTime(30*time.Second),
	)
	if err != nil {
		t.Fatalf("NewDB failed: %v", err)
	}
	var _ host.Component = d
	var _ host.Starter = d
	var _ host.Stopper = d
	var _ host.HealthChecker = d

	if err := d.Health(context.Background()); err != nil {
		t.Fatalf("Health failed: %v", err)
	}
	if err := d.OnStop(context.Background()); err != nil {
		t.Fatalf("OnStop failed: %v", err)
	}
	st.mu.Lock()
	closed := st.closed
	st.mu.Unlock()
	if !closed {
		t.Fatal("expected underlying conn to close on OnStop")
	}

	failSt := newStub(t, "fail")
	failSt.pingErr = errors.New("boom")
	if _, err := data.NewDB(
		context.Background(),
		data.WithDriver("ggo_mem_v5"),
		data.WithDSN("fail"),
		data.WithMaxOpenConns(2),
		data.WithMaxIdleConns(1),
		data.WithConnMaxLifetime(time.Minute),
		data.WithConnMaxIdleTime(30*time.Second),
	); err == nil {
		t.Fatal("expected NewDB to fail fast when PingContext fails")
	}
}

func TestSQLTXDBTXPrepareContext(t *testing.T) {
	var _ sqltx.DBTX = (*sql.DB)(nil)
	var _ sqltx.DBTX = (*sql.Tx)(nil)

	newStub(t, "prep")
	db, err := sql.Open("ggo_mem_v5", "prep")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	exec := sqltx.Executor(context.Background(), db)
	stmt, err := exec.PrepareContext(context.Background(), "SELECT 1")
	if err != nil {
		t.Fatalf("PrepareContext failed: %v", err)
	}
	defer stmt.Close()
}

func TestSQLTXExecutorPoolIsolation(t *testing.T) {
	newStub(t, "iso1")
	newStub(t, "iso2")
	db1, err := sql.Open("ggo_mem_v5", "iso1")
	if err != nil {
		t.Fatal(err)
	}
	defer db1.Close()
	db2, err := sql.Open("ggo_mem_v5", "iso2")
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()

	tx1, err := db1.BeginTx(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx1.Rollback() }()

	ctx := sqltx.WithTx(context.Background(), db1, tx1)
	if got := sqltx.Executor(ctx, db1); got != tx1 {
		t.Fatalf("same pool Executor = %T, want tx1", got)
	}
	if got := sqltx.Executor(ctx, db2); got != db2 {
		t.Fatalf("mismatched pool Executor = %T, want db2", got)
	}
	if got := sqltx.Executor(ctx, nil); got != (*sql.DB)(nil) {
		t.Fatalf("nil db Executor = %T (%v), want typed-nil *sql.DB", got, got)
	}
	nilPoolCtx := sqltx.WithTx(context.Background(), nil, tx1)
	if got := sqltx.Executor(nilPoolCtx, nil); got != (*sql.DB)(nil) {
		t.Fatalf("nil entry pool Executor = %T (%v), want typed-nil *sql.DB", got, got)
	}
}

func TestTxManagerSPISavepointAndPanicRollback(t *testing.T) {
	st := newStub(t, "tx")
	db, err := sql.Open("ggo_mem_v5", "tx")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	tm, err := data.NewTxManager(data.WithDB(db), data.WithCommitTimeout(time.Second))
	if err != nil {
		t.Fatalf("NewTxManager failed: %v", err)
	}
	var _ spi.TxManager = tm

	err = tm.WithinTx(context.Background(), func(ctx context.Context) error {
		spErr := tm.WithinTx(ctx, func(ctx context.Context) error {
			return errors.New("inner fail")
		}, spi.WithSavepoint(true))
		if spErr == nil {
			t.Fatal("expected inner savepoint error")
		}
		return nil
	}, spi.WithIsolation(spi.IsolationSerializable), spi.WithReadOnly(false))
	if err != nil {
		t.Fatalf("WithinTx failed: %v", err)
	}

	st.mu.Lock()
	joined := strings.Join(st.stmts, ";")
	lastIso := st.lastIso
	commits, rollbacks := st.commits, st.rollbacks
	st.mu.Unlock()
	if lastIso != driver.IsolationLevel(sql.LevelSerializable) {
		t.Fatalf("BeginTx isolation = %v, want %v", lastIso, driver.IsolationLevel(sql.LevelSerializable))
	}
	if !strings.Contains(joined, "SAVEPOINT ggo_sp_") || !strings.Contains(joined, "ROLLBACK TO SAVEPOINT ggo_sp_") || !strings.Contains(joined, "RELEASE SAVEPOINT ggo_sp_") {
		t.Fatalf("expected standard SQL savepoint + release statements, got: %s", joined)
	}
	if strings.Index(joined, "ROLLBACK TO SAVEPOINT ggo_sp_") > strings.Index(joined, "RELEASE SAVEPOINT ggo_sp_") {
		t.Fatalf("RELEASE SAVEPOINT must follow ROLLBACK TO SAVEPOINT, got: %s", joined)
	}
	if commits != 1 || rollbacks != 0 {
		t.Fatalf("commits=%d rollbacks=%d, want 1/0", commits, rollbacks)
	}

	// Nil context must return error instead of panicking.
	//lint:ignore SA1012 intentionally verifying nil context guard
	if err := tm.WithinTx(nil, func(context.Context) error { return nil }); err == nil {
		t.Fatal("expected nil context error")
	}

	// Panic inside outer tx must roll back and re-panic.
	defer func() {
		if r := recover(); r != "tx-panic" {
			t.Fatalf("expected panic 'tx-panic', got %v", r)
		}
		st.mu.Lock()
		rb := st.rollbacks
		st.mu.Unlock()
		if rb != 1 {
			t.Fatalf("rollbacks after panic = %d, want 1", rb)
		}
	}()
	_ = tm.WithinTx(context.Background(), func(ctx context.Context) error {
		panic("tx-panic")
	})
}

func TestTxManagerIgnoresErrTxDoneAfterCancel(t *testing.T) {
	st := newStub(t, "txdone")
	st.rbErr = sql.ErrTxDone
	db, err := sql.Open("ggo_mem_v5", "txdone")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tm, err := data.NewTxManager(data.WithDB(db))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	err = tm.WithinTx(ctx, func(context.Context) error {
		cancel()
		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) || errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("expected ErrTxDone ignored after cancel, got %v", err)
	}
	err = tm.WithinTx(t.Context(), func(context.Context) error {
		return errors.New("app error")
	})
	if !errors.Is(err, sql.ErrTxDone) {
		t.Fatalf("expected ErrTxDone surfaced when ctx active, got %v", err)
	}
}

func TestDataNestedTxOptionsNilGuardsMaxIdleZeroAndValidationErrors(t *testing.T) {
	newStub(t, "edges")
	d, err := data.NewDB(
		t.Context(),
		data.WithDriver("ggo_mem_v5"),
		data.WithDSN("edges"),
		data.WithMaxOpenConns(2),
		data.WithMaxIdleConns(0),
		data.WithConnMaxLifetime(time.Minute),
		data.WithConnMaxIdleTime(30*time.Second),
	)
	if err != nil {
		t.Fatalf("expected WithMaxIdleConns(0) accepted, got %v", err)
	}
	defer func() { _ = d.OnStop(t.Context()) }()
	//lint:ignore SA1012 intentionally verifying nil context guard
	if err := d.Health(nil); err == nil {
		t.Fatal("expected Health(nil) error")
	}

	// Descriptive NewDB validation errors.
	if _, err := data.NewDB(t.Context(), data.WithDriver("ggo_mem_v5")); err == nil || !strings.Contains(err.Error(), "dsn") {
		t.Fatalf("expected descriptive missing dsn error, got %v", err)
	}
	if _, err := data.NewDB(
		t.Context(),
		data.WithDriver("ggo_mem_v5"),
		data.WithDSN("edges"),
		data.WithMaxOpenConns(1),
		data.WithMaxIdleConns(2),
		data.WithConnMaxLifetime(time.Minute),
		data.WithConnMaxIdleTime(30*time.Second),
	); err == nil || !strings.Contains(err.Error(), "maxIdle") {
		t.Fatalf("expected descriptive maxIdle error, got %v", err)
	}

	tm, err := data.NewTxManager(data.WithDB(d.SQL()))
	if err != nil {
		t.Fatal(err)
	}
	if err := tm.WithinTx(t.Context(), nil); err == nil {
		t.Fatal("expected nil tx func error")
	}

	// Nested incompatible ReadOnly and Isolation rejected when !Savepoint.
	err = tm.WithinTx(t.Context(), func(ctx context.Context) error {
		if e := tm.WithinTx(ctx, func(context.Context) error { return nil }, spi.WithIsolation(spi.IsolationSerializable)); e == nil {
			t.Fatal("expected incompatible nested isolation rejected")
		}
		if e := tm.WithinTx(ctx, func(context.Context) error { return nil }, spi.WithReadOnly(true)); e == nil {
			t.Fatal("expected nested read-only inside read-write rejected")
		}
		return tm.WithinTx(ctx, func(context.Context) error { return nil })
	}, spi.WithIsolation(spi.IsolationReadCommitted))
	if err != nil {
		t.Fatalf("compatible nested tx failed: %v", err)
	}

	// Default nested tx inside read-only outer tx still succeeds.
	err = tm.WithinTx(t.Context(), func(ctx context.Context) error {
		return tm.WithinTx(ctx, func(context.Context) error { return nil })
	}, spi.WithReadOnly(true))
	if err != nil {
		t.Fatalf("default nested tx inside read-only outer failed: %v", err)
	}

	// Savepoint still checks nested tx options.
	err = tm.WithinTx(t.Context(), func(ctx context.Context) error {
		if e := tm.WithinTx(
			ctx,
			func(context.Context) error { return nil },
			spi.WithSavepoint(true),
			spi.WithIsolation(spi.IsolationSerializable),
		); e == nil {
			t.Fatal("expected incompatible savepoint isolation rejected")
		}
		return nil
	}, spi.WithIsolation(spi.IsolationReadCommitted))
	if err != nil {
		t.Fatal(err)
	}

	// Independent *sql.DB pools can nest in the same ctx while sqltx.Current returns innermost tx.
	newStub(t, "pool2")
	db2, err := sql.Open("ggo_mem_v5", "pool2")
	if err != nil {
		t.Fatal(err)
	}
	defer db2.Close()
	tm2, err := data.NewTxManager(data.WithDB(db2))
	if err != nil {
		t.Fatal(err)
	}
	err = tm.WithinTx(t.Context(), func(c1 context.Context) error {
		tx1 := sqltx.Current(c1)
		if tx1 == nil {
			return errors.New("missing outer tx")
		}
		return tm2.WithinTx(c1, func(c2 context.Context) error {
			tx2 := sqltx.Current(c2)
			if tx2 == nil || tx2 == tx1 {
				return errors.New("expected distinct inner tx from Current")
			}
			if sqltx.Executor(c2, d.SQL()) != tx1 || sqltx.Executor(c2, db2) != tx2 {
				return errors.New("Executor returned wrong pool tx")
			}
			return nil
		})
	})
	if err != nil {
		t.Fatalf("independent nested pools failed: %v", err)
	}

	// Failing RELEASE SAVEPOINT triggers ROLLBACK TO SAVEPOINT.
	relSt := newStub(t, "relfail")
	relSt.relErr = errors.New("release failed")
	relDB, err := sql.Open("ggo_mem_v5", "relfail")
	if err != nil {
		t.Fatal(err)
	}
	defer relDB.Close()
	relTM, err := data.NewTxManager(data.WithDB(relDB))
	if err != nil {
		t.Fatal(err)
	}
	err = relTM.WithinTx(t.Context(), func(ctx context.Context) error {
		return relTM.WithinTx(ctx, func(context.Context) error { return nil }, spi.WithSavepoint(true))
	})
	if err == nil || !strings.Contains(err.Error(), "release failed") {
		t.Fatalf("expected release failure, got %v", err)
	}
	relSt.mu.Lock()
	joined := strings.Join(relSt.stmts, ";")
	relSt.mu.Unlock()
	if !strings.Contains(joined, "ROLLBACK TO SAVEPOINT ggo_sp_") {
		t.Fatalf("expected ROLLBACK TO SAVEPOINT after RELEASE failure, got: %s", joined)
	}
}
