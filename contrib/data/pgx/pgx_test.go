package pgxdata

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type fakeTx struct {
	execs     []string
	committed bool
	rolled    bool
	errOnExec error
}

func (t *fakeTx) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	t.execs = append(t.execs, sql)
	return pgconn.CommandTag{}, t.errOnExec
}
func (t *fakeTx) Commit(context.Context) error   { t.committed = true; return nil }
func (t *fakeTx) Rollback(context.Context) error { t.rolled = true; return nil }

type fakePool struct {
	mu      sync.Mutex
	pingErr error
	closed  atomic.Bool
	txs     []*fakeTx
}

func (p *fakePool) Ping(context.Context) error { return p.pingErr }
func (p *fakePool) Close()                     { p.closed.Store(true) }
func (p *fakePool) BeginTx(context.Context, pgx.TxOptions) (pgxTx, error) {
	tx := &fakeTx{}
	p.mu.Lock()
	p.txs = append(p.txs, tx)
	p.mu.Unlock()
	return tx, nil
}

func TestInterfaceCompliance(t *testing.T) {
	var _ spi.TxManager = (*Manager)(nil)
	var _ host.Component = (*Manager)(nil)
	var _ host.Starter = (*Manager)(nil)
	var _ host.Stopper = (*Manager)(nil)
	var _ host.HealthChecker = (*Manager)(nil)
}

func TestNewRejectsNilOptionAndNilPool(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("expected error for nil option")
	}
	if _, err := New(); err == nil {
		t.Fatal("expected error when no pool or DSN is provided")
	}
}

func TestCommitRollbackPanicAndSavepoint(t *testing.T) {
	fp := &fakePool{}
	mgr, err := New(withPool(fp))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	// Commit + savepoint rollback + release after rollback.
	err = mgr.WithinTx(context.Background(), func(ctx context.Context) error {
		spErr := mgr.WithinTx(ctx, func(spCtx context.Context) error {
			return errors.New("inner fail")
		}, spi.WithSavepoint(true))
		if spErr == nil {
			t.Fatal("expected inner error")
		}
		return nil
	}, spi.WithIsolation(spi.IsolationReadCommitted))
	if err != nil {
		t.Fatalf("WithinTx: %v", err)
	}
	if len(fp.txs) != 1 || !fp.txs[0].committed || fp.txs[0].rolled {
		t.Fatalf("expected 1 committed tx, got %+v", fp.txs)
	}
	joined := strings.Join(fp.txs[0].execs, " | ")
	if !strings.Contains(joined, "SAVEPOINT ggo_sp_") ||
		!strings.Contains(joined, "ROLLBACK TO SAVEPOINT ggo_sp_") ||
		!strings.Contains(joined, "RELEASE SAVEPOINT ggo_sp_") {
		t.Fatalf("expected SAVEPOINT + ROLLBACK TO + RELEASE with ggo_sp_ prefix, got %q", joined)
	}

	// Panic recovery must roll back using non-canceled context and re-panic.
	ctx, cancel := context.WithCancel(context.Background())
	func() {
		defer func() {
			if rec := recover(); rec == nil {
				t.Fatal("expected panic to propagate")
			}
		}()
		_ = mgr.WithinTx(ctx, func(context.Context) error {
			cancel()
			panic("boom")
		})
	}()
	if len(fp.txs) != 2 || !fp.txs[1].rolled || fp.txs[1].committed {
		t.Fatalf("expected second tx rolled back on panic, got %+v", fp.txs[1])
	}
}

func TestCrossPoolIsolation(t *testing.T) {
	mgrA, err := New(withPool(&fakePool{}))
	if err != nil {
		t.Fatalf("New A: %v", err)
	}
	mgrB, err := New(withPool(&fakePool{}))
	if err != nil {
		t.Fatalf("New B: %v", err)
	}

	err = mgrA.WithinTx(context.Background(), func(ctx context.Context) error {
		return mgrB.WithinTx(ctx, func(context.Context) error {
			return nil
		}, spi.WithSavepoint(true))
	})
	if !errors.Is(err, ErrWrongPool) {
		t.Fatalf("expected ErrWrongPool, got %v", err)
	}
}

func TestLifecycleHooks(t *testing.T) {
	fp := &fakePool{}
	mgr, err := New(withPool(fp))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := mgr.OnStart(context.Background()); err != nil {
		t.Fatalf("OnStart: %v", err)
	}
	if err := mgr.Health(context.Background()); err != nil {
		t.Fatalf("Health: %v", err)
	}
	if err := mgr.OnStop(context.Background()); err != nil {
		t.Fatalf("OnStop: %v", err)
	}
	if fp.closed.Load() {
		t.Fatal("OnStop closed a caller-borrowed pool")
	}
}

func TestOwnedPoolClosedOnStop(t *testing.T) {
	fp := &fakePool{}
	mgr, err := New(withPoolFactory(func(context.Context) (poolIface, error) {
		return fp, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.OnStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := mgr.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !fp.closed.Load() {
		t.Fatal("expected owned pool closed on OnStop")
	}
}

func TestConcurrentEnsurePoolClosesDuplicates(t *testing.T) {
	var created []*fakePool
	var mu sync.Mutex
	start := make(chan struct{})

	mgr, err := New(withPoolFactory(func(context.Context) (poolIface, error) {
		<-start
		fp := &fakePool{}
		mu.Lock()
		created = append(created, fp)
		mu.Unlock()
		return fp, nil
	}))
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	var wg sync.WaitGroup
	got := make([]poolIface, 4)
	for i := range got {
		idx := i
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("ensurePool[%d] panic: %v", idx, r)
				}
			}()
			p, err := mgr.ensurePool(context.Background())
			if err != nil {
				t.Errorf("ensurePool[%d]: %v", idx, err)
			}
			got[idx] = p
		})
	}
	close(start)
	wg.Wait()

	// Singleflight must construct exactly one pool instance shared by all callers.
	if len(created) != 1 {
		t.Fatalf("expected 1 pool created via singleflight, got %d", len(created))
	}
	survivor := got[0]
	for i, p := range got {
		if p != survivor {
			t.Fatalf("caller %d received a different pool instance", i)
		}
	}
}

func TestManagerWithName(t *testing.T) {
	m, err := New(WithName("custom-pgx"), WithDSN("postgres://user:pass@127.0.0.1:5432/db"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if m.Name() != "custom-pgx" {
		t.Fatalf("Name() = %q, want custom-pgx", m.Name())
	}
}

func TestNestedTxRejectsStricterOptions(t *testing.T) {
	mgr, err := New(withPool(&fakePool{}))
	if err != nil {
		t.Fatal(err)
	}
	err = mgr.WithinTx(t.Context(), func(ctx context.Context) error {
		if err := mgr.WithinTx(ctx, func(context.Context) error { return nil }, spi.WithIsolation(spi.IsolationSerializable)); err == nil {
			t.Fatal("expected stricter nested isolation rejected")
		}
		if err := mgr.WithinTx(ctx, func(context.Context) error { return nil }, spi.WithReadOnly(true)); err == nil {
			t.Fatal("expected nested read-only inside read-write rejected")
		}
		return mgr.WithinTx(ctx, func(context.Context) error { return nil })
	}, spi.WithIsolation(spi.IsolationReadCommitted))
	if err != nil {
		t.Fatalf("unexpected error for compatible nesting: %v", err)
	}
	// Read-write inner tx inside read-only outer tx must fail closed (with and without savepoint).
	err = mgr.WithinTx(t.Context(), func(ctx context.Context) error {
		if err := mgr.WithinTx(ctx, func(context.Context) error { return nil }, spi.WithReadOnly(false)); err == nil {
			t.Fatal("expected read-write nested inside read-only rejected")
		}
		if err := mgr.WithinTx(ctx, func(context.Context) error { return nil }, spi.WithReadOnly(false), spi.WithSavepoint(true)); err == nil {
			t.Fatal("expected read-write savepoint nested inside read-only rejected")
		}
		return mgr.WithinTx(ctx, func(context.Context) error { return nil }, spi.WithReadOnly(true))
	}, spi.WithReadOnly(true))
	if err != nil {
		t.Fatalf("unexpected error for matching read-only nesting: %v", err)
	}
	// Any non-default isolation differing from outer must be rejected (matches kit/data).
	err = mgr.WithinTx(t.Context(), func(ctx context.Context) error {
		if err := mgr.WithinTx(ctx, func(context.Context) error { return nil }, spi.WithIsolation(spi.IsolationReadCommitted)); err == nil {
			t.Fatal("expected weaker nested isolation rejected")
		}
		return mgr.WithinTx(ctx, func(context.Context) error { return nil }, spi.WithIsolation(spi.IsolationSerializable))
	}, spi.WithIsolation(spi.IsolationSerializable))
	if err != nil {
		t.Fatalf("expected matching nested isolation accepted, got %v", err)
	}
}

type deadlineCheckTx struct {
	fakeTx
	rbDeadlines []bool
}

func (t *deadlineCheckTx) Exec(ctx context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	if strings.HasPrefix(sql, "ROLLBACK TO SAVEPOINT") || strings.HasPrefix(sql, "RELEASE SAVEPOINT") {
		_, ok := ctx.Deadline()
		t.rbDeadlines = append(t.rbDeadlines, ok)
	}
	return pgconn.CommandTag{}, nil
}
func (t *deadlineCheckTx) Rollback(ctx context.Context) error {
	_, ok := ctx.Deadline()
	t.rbDeadlines = append(t.rbDeadlines, ok)
	return nil
}

type deadlinePool struct {
	fakePool
	tx *deadlineCheckTx
}

func (p *deadlinePool) BeginTx(context.Context, pgx.TxOptions) (pgxTx, error) {
	p.tx = &deadlineCheckTx{}
	return p.tx, nil
}

func TestRollbackUsesBoundedTimeout(t *testing.T) {
	dp := &deadlinePool{}
	mgr, err := New(withPool(dp))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	_ = mgr.WithinTx(ctx, func(txCtx context.Context) error {
		cancel()
		_ = mgr.WithinTx(txCtx, func(context.Context) error {
			return errors.New("sp fail")
		}, spi.WithSavepoint(true))
		return errors.New("tx fail")
	})
	if dp.tx == nil || len(dp.tx.rbDeadlines) < 3 {
		t.Fatalf("expected bounded rollback calls, got %+v", dp.tx)
	}
	for i, hasDeadline := range dp.tx.rbDeadlines {
		if !hasDeadline {
			t.Fatalf("rollback call %d had no deadline", i)
		}
	}
}

type commitFailTx struct {
	fakeTx
	commitErr     error
	rbHasDeadline bool
	rbCalled      bool
}

func (t *commitFailTx) Commit(context.Context) error { return t.commitErr }
func (t *commitFailTx) Rollback(ctx context.Context) error {
	t.rbCalled = true
	_, t.rbHasDeadline = ctx.Deadline()
	return nil
}

type singleTxPool struct {
	fakePool
	tx pgxTx
}

func (p *singleTxPool) BeginTx(context.Context, pgx.TxOptions) (pgxTx, error) {
	return p.tx, nil
}

func TestRollbackOnCanceledCommit(t *testing.T) {
	tx := &commitFailTx{commitErr: context.Canceled}
	mgr, err := New(withPool(&singleTxPool{tx: tx}))
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.WithinTx(t.Context(), func(context.Context) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled commit error, got %v", err)
	}
	if !tx.rbCalled || !tx.rbHasDeadline {
		t.Fatalf("expected bounded rollback on canceled commit, got called=%t deadline=%t", tx.rbCalled, tx.rbHasDeadline)
	}

	tx2 := &commitFailTx{}
	mgr2, err := New(withPool(&singleTxPool{tx: tx2}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	err = mgr2.WithinTx(ctx, func(context.Context) error {
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) || !tx2.rbCalled || !tx2.rbHasDeadline {
		t.Fatalf("expected pre-commit cancel to roll back without commit: err=%v called=%t deadline=%t",
			err, tx2.rbCalled, tx2.rbHasDeadline)
	}
}

type spRollbackTx struct {
	fakeTx
	rbErr error
}

func (t *spRollbackTx) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	t.execs = append(t.execs, sql)
	if strings.HasPrefix(sql, "ROLLBACK TO SAVEPOINT") {
		return pgconn.CommandTag{}, t.rbErr
	}
	return pgconn.CommandTag{}, nil
}

func TestSavepointSkipsReleaseOnRollbackFailureAndIgnoresTxClosedWhenCanceled(t *testing.T) {
	rbBoom := errors.New("sp rollback failed")
	tx := &spRollbackTx{rbErr: rbBoom}
	mgr, err := New(withPool(&singleTxPool{tx: tx}))
	if err != nil {
		t.Fatal(err)
	}
	innerErr := errors.New("inner")
	err = mgr.WithinTx(t.Context(), func(txCtx context.Context) error {
		spErr := mgr.WithinTx(txCtx, func(context.Context) error {
			return innerErr
		}, spi.WithSavepoint(true))
		if !errors.Is(spErr, innerErr) || !errors.Is(spErr, rbBoom) {
			t.Fatalf("expected joined inner + rbErr, got %v", spErr)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range tx.execs {
		if strings.HasPrefix(stmt, "RELEASE SAVEPOINT") {
			t.Fatalf("RELEASE SAVEPOINT must be skipped after rollback failure, got %v", tx.execs)
		}
	}

	// When ctx is canceled and ROLLBACK TO SAVEPOINT returns pgx.ErrTxClosed, ignore ErrTxClosed.
	tx2 := &spRollbackTx{rbErr: pgx.ErrTxClosed}
	mgr2, err := New(withPool(&singleTxPool{tx: tx2}))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	_ = mgr2.WithinTx(ctx, func(txCtx context.Context) error {
		cancel()
		spErr := mgr2.WithinTx(txCtx, func(context.Context) error {
			return context.Canceled
		}, spi.WithSavepoint(true))
		if !errors.Is(spErr, context.Canceled) || errors.Is(spErr, pgx.ErrTxClosed) {
			t.Fatalf("expected ErrTxClosed suppressed on canceled ctx, got %v", spErr)
		}
		return nil
	})
}

func TestNilContextAndPoolTuningOptions(t *testing.T) {
	mgr, err := New(withPool(&fakePool{}))
	if err != nil {
		t.Fatal(err)
	}
	var nilCtx context.Context
	if _, _, err := mgr.TxFromContext(nilCtx); err == nil {
		t.Fatal("TxFromContext accepted nil context")
	}
	if err := mgr.WithinTx(nilCtx, func(context.Context) error { return nil }); err == nil {
		t.Fatal("WithinTx accepted nil context")
	}
	if err := mgr.Health(nilCtx); err == nil {
		t.Fatal("Health accepted nil context")
	}
	if err := mgr.OnStart(nilCtx); err == nil {
		t.Fatal("OnStart accepted nil context")
	}
	if err := mgr.OnStop(nilCtx); err == nil {
		t.Fatal("OnStop accepted nil context")
	}

	const dsn = "postgres://user:pass@127.0.0.1:5432/db"
	for _, opt := range []Option{WithMaxConns(0), WithMinConns(-1), WithMaxConnLifetime(0), WithMaxConnIdleTime(0)} {
		if _, err := New(WithDSN(dsn), opt); err == nil {
			t.Fatal("expected invalid pool tuning option rejected")
		}
	}
	if _, err := New(WithDSN(dsn), WithMaxConns(2), WithMinConns(5)); err == nil {
		t.Fatal("expected minConns > maxConns rejected")
	}
	if _, err := New(
		WithDSN(dsn),
		WithMaxConns(10),
		WithMinConns(2),
		WithMaxConnLifetime(time.Hour),
		WithMaxConnIdleTime(10*time.Minute),
	); err != nil {
		t.Fatalf("expected valid tuning options accepted, got %v", err)
	}
}

func TestMapIsoLevel(t *testing.T) {
	cases := []struct {
		level   spi.IsolationLevel
		want    pgx.TxIsoLevel
		wantErr bool
	}{
		{spi.IsolationDefault, "", false},
		{spi.IsolationReadUncommitted, pgx.ReadUncommitted, false},
		{spi.IsolationReadCommitted, pgx.ReadCommitted, false},
		{spi.IsolationWriteCommitted, "", true},
		{spi.IsolationRepeatableRead, pgx.RepeatableRead, false},
		{spi.IsolationSnapshot, pgx.RepeatableRead, false},
		{spi.IsolationSerializable, pgx.Serializable, false},
		{spi.IsolationLinearizable, pgx.Serializable, false},
	}
	for _, tc := range cases {
		got, err := mapIsoLevel(tc.level)
		if (err != nil) != tc.wantErr {
			t.Errorf("mapIsoLevel(%s) err=%v wantErr=%v", tc.level, err, tc.wantErr)
		}
		if got != tc.want {
			t.Errorf("mapIsoLevel(%s) = %q, want %q", tc.level, got, tc.want)
		}
	}
}

type releaseFailTx struct {
	fakeTx
	rbCalled      bool
	rbHasDeadline bool
}

func (t *releaseFailTx) Exec(_ context.Context, sql string, _ ...any) (pgconn.CommandTag, error) {
	t.execs = append(t.execs, sql)
	if strings.HasPrefix(sql, "RELEASE SAVEPOINT") {
		return pgconn.CommandTag{}, errors.New("release failed")
	}
	return pgconn.CommandTag{}, nil
}

func (t *releaseFailTx) Rollback(ctx context.Context) error {
	t.rbCalled = true
	_, t.rbHasDeadline = ctx.Deadline()
	return nil
}

type deadlinePingPool struct {
	fakePool
	hasDeadline bool
}

func (p *deadlinePingPool) Ping(ctx context.Context) error {
	_, p.hasDeadline = ctx.Deadline()
	return nil
}

func TestInvalidDSNHealthTimeoutCommitAndReleaseSavepointRollback(t *testing.T) {
	if _, err := New(WithDSN("://bad dsn")); err == nil {
		t.Fatal("expected invalid DSN rejected in New")
	}

	dp := &deadlinePingPool{}
	mHealth, err := New(withPool(dp))
	if err != nil {
		t.Fatal(err)
	}
	if err := mHealth.Health(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !dp.hasDeadline {
		t.Fatal("expected Health to apply a default timeout deadline")
	}

	// Non-canceled Commit error must still trigger Rollback with a deadline.
	cfTx := &commitFailTx{commitErr: errors.New("serialization failure")}
	mCommit, err := New(withPool(&singleTxPool{tx: cfTx}))
	if err != nil {
		t.Fatal(err)
	}
	if err := mCommit.WithinTx(t.Context(), func(context.Context) error { return nil }); err == nil {
		t.Fatal("expected commit failure")
	}
	if !cfTx.rbCalled || !cfTx.rbHasDeadline {
		t.Fatalf("expected rollback on any commit failure, got called=%t deadline=%t", cfTx.rbCalled, cfTx.rbHasDeadline)
	}

	// Failed RELEASE SAVEPOINT must trigger Rollback with a deadline.
	rfTx := &releaseFailTx{}
	mRel, err := New(withPool(&singleTxPool{tx: rfTx}))
	if err != nil {
		t.Fatal(err)
	}
	_ = mRel.WithinTx(t.Context(), func(txCtx context.Context) error {
		return mRel.WithinTx(txCtx, func(context.Context) error { return nil }, spi.WithSavepoint(true))
	})
	if !rfTx.rbCalled || !rfTx.rbHasDeadline {
		t.Fatalf("expected rollback on failed RELEASE SAVEPOINT, got called=%t deadline=%t", rfTx.rbCalled, rfTx.rbHasDeadline)
	}

	// Unsupported IsolationWriteCommitted must fail in WithinTx.
	if err := mHealth.WithinTx(t.Context(), func(context.Context) error { return nil }, spi.WithIsolation(spi.IsolationWriteCommitted)); err == nil {
		t.Fatal("expected IsolationWriteCommitted rejected in WithinTx")
	}
}
