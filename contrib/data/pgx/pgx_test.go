package pgxdata

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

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
	pingErr error
	closed  atomic.Bool
	txs     []*fakeTx
}

func (p *fakePool) Ping(context.Context) error { return p.pingErr }
func (p *fakePool) Close()                     { p.closed.Store(true) }
func (p *fakePool) BeginTx(context.Context, pgx.TxOptions) (pgxTx, error) {
	tx := &fakeTx{}
	p.txs = append(p.txs, tx)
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
	}, spi.WithIsolation(sql.LevelReadCommitted))
	if err != nil {
		t.Fatalf("WithinTx: %v", err)
	}
	if len(fp.txs) != 1 || !fp.txs[0].committed || fp.txs[0].rolled {
		t.Fatalf("expected 1 committed tx, got %+v", fp.txs)
	}
	joined := strings.Join(fp.txs[0].execs, " | ")
	if !strings.Contains(joined, "SAVEPOINT sp_") ||
		!strings.Contains(joined, "ROLLBACK TO SAVEPOINT sp_") ||
		!strings.Contains(joined, "RELEASE SAVEPOINT sp_") {
		t.Fatalf("expected SAVEPOINT + ROLLBACK TO + RELEASE, got %q", joined)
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
	if !fp.closed.Load() {
		t.Fatal("expected pool closed on OnStop")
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
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			p, err := mgr.ensurePool(context.Background())
			if err != nil {
				t.Errorf("ensurePool[%d]: %v", idx, err)
			}
			got[idx] = p
		}(i)
	}
	close(start)
	wg.Wait()

	// All callers must receive the exact same surviving pool, and all duplicates must be closed.
	survivor := got[0]
	for i, p := range got {
		if p != survivor {
			t.Fatalf("caller %d received a different pool instance", i)
		}
	}
	closedCount := 0
	for _, fp := range created {
		if fp.closed.Load() {
			closedCount++
		}
	}
	if closedCount != len(created)-1 {
		t.Fatalf("expected %d closed duplicate pools, got %d (created=%d)", len(created)-1, closedCount, len(created))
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
		if err := mgr.WithinTx(ctx, func(context.Context) error { return nil }, spi.WithIsolation(sql.LevelSerializable)); err == nil {
			t.Fatal("expected stricter nested isolation rejected")
		}
		if err := mgr.WithinTx(ctx, func(context.Context) error { return nil }, spi.WithReadOnly(true)); err == nil {
			t.Fatal("expected nested read-only inside read-write rejected")
		}
		return mgr.WithinTx(ctx, func(context.Context) error { return nil })
	}, spi.WithIsolation(sql.LevelReadCommitted))
	if err != nil {
		t.Fatalf("unexpected error for compatible nesting: %v", err)
	}
	// Default nested tx inside read-only outer tx must still succeed.
	err = mgr.WithinTx(t.Context(), func(ctx context.Context) error {
		return mgr.WithinTx(ctx, func(context.Context) error { return nil })
	}, spi.WithReadOnly(true))
	if err != nil {
		t.Fatalf("unexpected error inside read-only outer tx: %v", err)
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
