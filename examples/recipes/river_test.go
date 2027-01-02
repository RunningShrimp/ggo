package recipes

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"sync"
	"testing"
	"time"

	pgxdata "github.com/RunningShrimp/ggo/contrib/data/pgx"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivermigrate"
)

func TestRiver_MissingTransactionAndLifecycle(t *testing.T) {
	m, err := pgxdata.New(pgxdata.WithDSN("postgres://unused"))
	if err != nil {
		t.Fatal(err)
	}
	if err := insertReceipt(t.Context(), m, nil, sendReceiptArgs{}); err == nil {
		t.Fatal("accepted missing pgx transaction")
	}
	c, err := river.NewClient(riverpgxv5.New(nil), &river.Config{})
	if err != nil {
		t.Fatal(err)
	}
	w, err := riverTransport(c)
	if err != nil || w.Name() != "river" || w.Role() != host.RoleWorker {
		t.Fatalf("worker setup %v", err)
	}
	if err := w.Serve(t.Context()); err == nil {
		t.Fatal("ignored startup failure on insert-only River client")
	}
	if err := w.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestRiver_PostgresCommitRollbackAndDrain(t *testing.T) {
	dsn := os.Getenv("GGO_RECIPE_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("set GGO_RECIPE_POSTGRES_DSN for live PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	admin, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := "recipe_" + rand.Text()
	quoted := pgx.Identifier{schema}.Sanitize()
	defer func() {
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		defer admin.Close(cleanup)
		if _, err := admin.Exec(cleanup, "DROP SCHEMA IF EXISTS "+quoted+" CASCADE"); err != nil {
			t.Error(err)
		}
	}()
	if _, err := admin.Exec(ctx, "CREATE SCHEMA "+quoted); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = quoted
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	m, err := pgxdata.New(pgxdata.WithPool(pool))
	if err != nil {
		t.Fatal(err)
	}
	defer m.OnStop(ctx)
	if err := m.OnStart(ctx); err != nil {
		t.Fatal(err)
	}
	d := riverpgxv5.New(m.Pool())
	migrator, err := rivermigrate.New(d, &rivermigrate.Config{Schema: schema})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := migrator.Migrate(ctx, rivermigrate.DirectionUp, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "CREATE TABLE orders(tenant text NOT NULL, id text NOT NULL, PRIMARY KEY (tenant,id))"); err != nil {
		t.Fatal(err)
	}
	workers := river.NewWorkers()
	deliveries := make(chan sendReceiptArgs, 2)
	river.AddWorker(workers, river.WorkFunc(func(ctx context.Context, j *river.Job[sendReceiptArgs]) error {
		select {
		case deliveries <- j.Args:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}))
	c, err := river.NewClient(d, &river.Config{Schema: schema, Workers: workers, Queues: map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: 1}}, SoftStopTimeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	ctx = trusted(t, ctx)
	check := func(n int) {
		t.Helper()
		var orders, jobs int
		if err := pool.QueryRow(ctx, "SELECT (SELECT count(*) FROM orders),(SELECT count(*) FROM river_job)").Scan(&orders, &jobs); err != nil || orders != n || jobs != n {
			t.Fatalf("want %d orders and jobs, got %d/%d: %v", n, orders, jobs, err)
		}
	}
	abort := errors.New("abort outer transaction")
	err = m.WithinTx(ctx, func(txCtx context.Context) error {
		if err := placeOrder(txCtx, m, c, "rollback"); err != nil {
			return err
		}
		check(0)
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	check(0)
	if err := placeOrder(ctx, m, c, "commit"); err != nil {
		t.Fatal(err)
	}
	check(1)
	w, err := riverTransport(c)
	if err != nil {
		t.Fatal(err)
	}
	var service sync.WaitGroup
	service.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("river worker panicked: %v", r)
			}
		}()
		if err := w.Serve(ctx); err != nil {
			t.Error(err)
		}
	})
	defer func() {
		if err := w.Drain(ctx); err != nil {
			t.Error(err)
		}
		service.Wait()
	}()
	select {
	case args := <-deliveries:
		if args != (sendReceiptArgs{OrderID: "commit", Tenant: "north", TraceParent: traceParent}) {
			t.Fatalf("job %+v", args)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}
