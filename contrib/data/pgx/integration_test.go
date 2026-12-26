package pgxdata

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/RunningShrimp/ggo/core/spi"
)

func TestPostgresIntegration(t *testing.T) {
	if os.Getenv("GGO_INTEGRATION") != "1" {
		t.Skip("set GGO_INTEGRATION=1 with GGO_PG_DSN to run real Postgres integration test")
	}
	dsn := os.Getenv("GGO_PG_DSN")
	if dsn == "" {
		dsn = "postgres://ggo:ggo@127.0.0.1:55432/ggo?sslmode=disable"
	}

	ctx := context.Background()
	mgr, err := New(WithDSN(dsn))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := mgr.OnStart(ctx); err != nil {
		t.Fatalf("OnStart: %v", err)
	}
	defer func() { _ = mgr.OnStop(ctx) }()

	if err := mgr.Health(ctx); err != nil {
		t.Fatalf("Health: %v", err)
	}
	if st := mgr.Stat(); st == nil || st.TotalConns() < 1 {
		t.Fatalf("expected active pool stats, got %+v", st)
	}

	if _, err := mgr.Pool().Exec(ctx, `CREATE TABLE IF NOT EXISTS ggo_tx_test (id INT PRIMARY KEY, val TEXT)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	_, _ = mgr.Pool().Exec(ctx, `TRUNCATE ggo_tx_test`)

	// Outer tx commits row 1; inner savepoint rolls back row 2 and releases cleanly.
	err = mgr.WithinTx(ctx, func(txCtx context.Context) error {
		tx, ok, err := mgr.TxFromContext(txCtx)
		if err != nil || !ok {
			t.Fatalf("TxFromContext: ok=%v err=%v", ok, err)
		}
		if _, err := tx.Exec(txCtx, `INSERT INTO ggo_tx_test (id, val) VALUES (1, 'outer')`); err != nil {
			return err
		}
		spErr := mgr.WithinTx(txCtx, func(spCtx context.Context) error {
			spTx, _, err := mgr.TxFromContext(spCtx)
			if err != nil {
				return err
			}
			if _, err := spTx.Exec(spCtx, `INSERT INTO ggo_tx_test (id, val) VALUES (2, 'rolled-back')`); err != nil {
				return err
			}
			return errors.New("abort savepoint")
		}, spi.WithSavepoint(true))
		if spErr == nil {
			t.Fatal("expected savepoint error")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithinTx: %v", err)
	}

	var count int
	if err := mgr.Pool().QueryRow(ctx, `SELECT COUNT(*) FROM ggo_tx_test`).Scan(&count); err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 1 {
		t.Fatalf("expected 1 committed row (outer only), got %d", count)
	}

	// Cross-pool isolation against real pool.
	other, err := New(WithDSN(dsn))
	if err != nil {
		t.Fatalf("New other: %v", err)
	}
	if err := other.OnStart(ctx); err != nil {
		t.Fatalf("other OnStart: %v", err)
	}
	defer func() { _ = other.OnStop(ctx) }()

	err = mgr.WithinTx(ctx, func(txCtx context.Context) error {
		return other.WithinTx(txCtx, func(context.Context) error { return nil }, spi.WithSavepoint(true))
	})
	if !errors.Is(err, ErrWrongPool) {
		t.Fatalf("expected ErrWrongPool, got %v", err)
	}
}
