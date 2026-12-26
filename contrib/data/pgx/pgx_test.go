package pgxdata

import (
	"context"
	"database/sql"
	"errors"
	"strings"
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
	closed  bool
	txs     []*fakeTx
}

func (p *fakePool) Ping(context.Context) error { return p.pingErr }
func (p *fakePool) Close()                     { p.closed = true }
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
	if !fp.closed {
		t.Fatal("expected pool closed on OnStop")
	}
}
