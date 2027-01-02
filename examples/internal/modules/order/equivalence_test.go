package order_test

import (
	"context"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/adapter/grpcx"
	httpxadapter "github.com/RunningShrimp/ggo/examples/internal/modules/order/adapter/httpx"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/adapter/pricing"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/app"
	ordercontract "github.com/RunningShrimp/ggo/examples/internal/modules/order/contract"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/domain"
	"github.com/RunningShrimp/ggo/kit/client"
	"github.com/RunningShrimp/ggo/kit/data"
	"github.com/RunningShrimp/ggo/kit/outbox"
	"github.com/RunningShrimp/ggo/kit/resilience"
	"github.com/RunningShrimp/ggo/testkit"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

type headerVerifier struct{}

func (headerVerifier) Verify(_ context.Context, r *http.Request) (contract.Principal, error) {
	sub := r.Header.Get("X-Test-User")
	if sub == "" {
		return contract.Principal{}, contract.NewError(contract.KindUnauthenticated, "UNAUTHENTICATED", "missing user")
	}
	p := contract.Principal{Subject: sub, Tenant: r.Header.Get("X-Test-Tenant"), Perms: map[string]struct{}{}}
	for _, perm := range splitCSV(r.Header.Get("X-Test-Perms")) {
		p.Perms[perm] = struct{}{}
	}
	return p, nil
}

func splitCSV(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ',' {
			if v := s[start:i]; v != "" {
				out = append(out, v)
			}
			start = i + 1
		}
	}
	return out
}

type fakeClock struct {
	cur atomic.Int64
}

func newFakeClock(t time.Time) *fakeClock {
	c := &fakeClock{}
	c.cur.Store(t.UnixNano())
	return c
}
func (c *fakeClock) Now() time.Time          { return time.Unix(0, c.cur.Load()).UTC() }
func (c *fakeClock) Advance(d time.Duration) { c.cur.Add(int64(d)) }

type testEnv struct {
	ta      *testkit.TestApp
	mod     *order.Module
	clock   *fakeClock
	pricing domain.PricingPort
}

func newCatalog() map[string]pricing.Item {
	return map[string]pricing.Item{
		"sku-book":     {UnitCents: 120000, Stock: 50},
		"sku-empty":    {UnitCents: 5000, Stock: 0},
		"sku-overflow": {UnitCents: math.MaxInt64/2 + 1, Stock: 10},
	}
}

func setupEnv(t *testing.T, mode string) *testEnv {
	t.Helper()
	ctx := context.Background()
	db, err := data.NewDB(ctx,
		data.WithDriver("sqlite"),
		data.WithDSN("file:"+filepath.Join(t.TempDir(), "order.db")+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)"),
		data.WithMaxOpenConns(4),
		data.WithMaxIdleConns(2),
		data.WithConnMaxLifetime(5*time.Minute),
		data.WithConnMaxIdleTime(time.Minute),
	)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.OnStop(context.Background()) })

	local, err := pricing.NewLocal(pricing.WithCatalog(newCatalog()))
	if err != nil {
		t.Fatalf("local pricing: %v", err)
	}
	var port domain.PricingPort = local
	if mode == "remote" {
		ts := httptest.NewServer(pricing.PricingHTTPHandler(local))
		t.Cleanup(ts.Close)
		breaker, err := resilience.NewCircuitBreaker(resilience.WithFailureThreshold(5), resilience.WithOpenTimeout(5*time.Second))
		if err != nil {
			t.Fatalf("breaker: %v", err)
		}
		remote, err := pricing.NewRemote(pricing.WithBaseURL(ts.URL), pricing.WithBreaker(breaker))
		if err != nil {
			t.Fatalf("remote pricing: %v", err)
		}
		port = remote
	}

	clk := newFakeClock(time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC))
	mod, err := order.NewModule(ctx, order.WithDB(db.SQL()), order.WithPricing(port), order.WithClock(clk.Now))
	if err != nil {
		t.Fatalf("new module: %v", err)
	}
	ta := testkit.NewAppWithOptions(t,
		func(s *httpx.Server) { mod.Routes(s) },
		httpx.WithAuthVerifier(headerVerifier{}),
		httpx.WithErrorMapper(order.ErrorMapper),
	)
	return &testEnv{ta: ta, mod: mod, clock: clk, pricing: port}
}

func TestDualAssemblyEquivalence(t *testing.T) {
	for _, mode := range []string{"local", "remote"} {
		mode := mode
		t.Run(mode, func(t *testing.T) {
			t.Run("happy_path_cents_and_outbox", func(t *testing.T) {
				env := setupEnv(t, mode)
				var created ordercontract.OrderSummary
				env.ta.Post("/v1/orders").
					Header("X-Test-User", "alice").
					Header("X-Test-Tenant", "t1").
					Header("X-Test-Perms", "order:create,order:pay,order:cancel").
					JSON(map[string]any{"sku": "sku-book", "quantity": 3}).
					Do().AssertStatus(http.StatusCreated).Decode(&created)
				if created.UnitCents != 120000 || created.AmountCents != 360000 || created.Status != string(domain.StatusPending) {
					t.Fatalf("unexpected created order: %+v", created)
				}
				n, err := env.mod.Repo.CountOutbox(context.Background(), "t1", created.ID, "order.created")
				if err != nil || n != 1 {
					t.Fatalf("expected 1 order.created outbox row, got n=%d err=%v", n, err)
				}

				var paid ordercontract.OrderSummary
				env.ta.Post("/v1/orders/"+created.ID+"/pay").
					Header("X-Test-User", "alice").
					Header("X-Test-Tenant", "t1").
					Header("X-Test-Perms", "order:pay").
					Do().AssertStatus(http.StatusOK).Decode(&paid)
				if paid.Status != string(domain.StatusPaid) {
					t.Fatalf("expected paid status, got %+v", paid)
				}
				n, err = env.mod.Repo.CountOutbox(context.Background(), "t1", created.ID, "order.paid")
				if err != nil || n != 1 {
					t.Fatalf("expected 1 order.paid outbox row, got n=%d err=%v", n, err)
				}
				env.ta.Post("/v1/orders/"+created.ID+"/pay").
					Header("X-Test-User", "alice").
					Header("X-Test-Tenant", "t1").
					Header("X-Test-Perms", "order:pay").
					Do().AssertStatus(http.StatusConflict)
			})

			t.Run("unknown_sku", func(t *testing.T) {
				env := setupEnv(t, mode)
				resp := env.ta.Post("/v1/orders").
					Header("X-Test-User", "alice").
					Header("X-Test-Tenant", "t1").
					Header("X-Test-Perms", "order:create").
					JSON(map[string]any{"sku": "sku-missing", "quantity": 1}).
					Do().AssertStatus(http.StatusBadRequest)
				resp.AssertJSONPath("error.code", httpxadapter.CodeUnknownSKU)
			})

			t.Run("money_cents_overflow", func(t *testing.T) {
				env := setupEnv(t, mode)
				resp := env.ta.Post("/v1/orders").
					Header("X-Test-User", "alice").
					Header("X-Test-Tenant", "t1").
					Header("X-Test-Perms", "order:create").
					JSON(map[string]any{"sku": "sku-overflow", "quantity": 2}).
					Do().AssertStatus(http.StatusBadRequest)
				resp.AssertJSONPath("error.code", httpxadapter.CodeAmountOverflow)
			})

			t.Run("out_of_stock", func(t *testing.T) {
				env := setupEnv(t, mode)
				resp := env.ta.Post("/v1/orders").
					Header("X-Test-User", "alice").
					Header("X-Test-Tenant", "t1").
					Header("X-Test-Perms", "order:create").
					JSON(map[string]any{"sku": "sku-empty", "quantity": 1}).
					Do().AssertStatus(http.StatusConflict)
				resp.AssertJSONPath("error.code", httpxadapter.CodeOutOfStock)
			})

			t.Run("tenant_and_owner_isolation", func(t *testing.T) {
				env := setupEnv(t, mode)
				var created ordercontract.OrderSummary
				env.ta.Post("/v1/orders").
					Header("X-Test-User", "alice").
					Header("X-Test-Tenant", "t1").
					Header("X-Test-Perms", "order:create").
					JSON(map[string]any{"sku": "sku-book", "quantity": 1}).
					Do().AssertStatus(http.StatusCreated).Decode(&created)

				// Different tenant cannot see or mutate the order.
				env.ta.Get("/v1/orders/"+created.ID).
					Header("X-Test-User", "bob").
					Header("X-Test-Tenant", "t2").
					Do().AssertStatus(http.StatusNotFound)
				env.ta.Post("/v1/orders/"+created.ID+"/cancel").
					Header("X-Test-User", "bob").
					Header("X-Test-Tenant", "t2").
					Header("X-Test-Perms", "order:cancel").
					Do().AssertStatus(http.StatusNotFound)

				// Different user in the same tenant is forbidden.
				env.ta.Get("/v1/orders/"+created.ID).
					Header("X-Test-User", "bob").
					Header("X-Test-Tenant", "t1").
					Do().AssertStatus(http.StatusForbidden).
					AssertJSONPath("error.code", httpxadapter.CodeForbidden)
			})

			t.Run("expiry", func(t *testing.T) {
				env := setupEnv(t, mode)
				var created ordercontract.OrderSummary
				env.ta.Post("/v1/orders").
					Header("X-Test-User", "alice").
					Header("X-Test-Tenant", "t1").
					Header("X-Test-Perms", "order:create").
					JSON(map[string]any{"sku": "sku-book", "quantity": 1}).
					Do().AssertStatus(http.StatusCreated).Decode(&created)

				env.clock.Advance(20 * time.Minute)
				env.ta.Post("/v1/orders/"+created.ID+"/pay").
					Header("X-Test-User", "alice").
					Header("X-Test-Tenant", "t1").
					Header("X-Test-Perms", "order:pay").
					Do().AssertStatus(http.StatusConflict).
					AssertJSONPath("error.code", httpxadapter.CodeExpired)

				var after ordercontract.OrderSummary
				env.ta.Get("/v1/orders/"+created.ID).
					Header("X-Test-User", "alice").
					Header("X-Test-Tenant", "t1").
					Do().AssertStatus(http.StatusOK).Decode(&after)
				if after.Status != string(domain.StatusExpired) {
					t.Fatalf("expected expired status after late pay, got %+v", after)
				}
			})

			t.Run("cancel_and_state_invariants", func(t *testing.T) {
				env := setupEnv(t, mode)
				var created ordercontract.OrderSummary
				env.ta.Post("/v1/orders").
					Header("X-Test-User", "alice").
					Header("X-Test-Tenant", "t1").
					Header("X-Test-Perms", "order:create").
					JSON(map[string]any{"sku": "sku-book", "quantity": 1}).
					Do().AssertStatus(http.StatusCreated).Decode(&created)

				var cancelled ordercontract.OrderSummary
				env.ta.Post("/v1/orders/"+created.ID+"/cancel").
					Header("X-Test-User", "alice").
					Header("X-Test-Tenant", "t1").
					Header("X-Test-Perms", "order:cancel").
					Do().AssertStatus(http.StatusOK).Decode(&cancelled)
				if cancelled.Status != string(domain.StatusCancelled) {
					t.Fatalf("expected cancelled status, got %+v", cancelled)
				}
				n, err := env.mod.Repo.CountOutbox(context.Background(), "t1", created.ID, "order.cancelled")
				if err != nil || n != 1 {
					t.Fatalf("expected 1 order.cancelled outbox row, got n=%d err=%v", n, err)
				}
				env.ta.Post("/v1/orders/"+created.ID+"/cancel").
					Header("X-Test-User", "alice").
					Header("X-Test-Tenant", "t1").
					Header("X-Test-Perms", "order:cancel").
					Do().AssertStatus(http.StatusConflict).
					AssertJSONPath("error.code", httpxadapter.CodeInvalidState)
				env.ta.Post("/v1/orders/"+created.ID+"/pay").
					Header("X-Test-User", "alice").
					Header("X-Test-Tenant", "t1").
					Header("X-Test-Perms", "order:pay").
					Do().AssertStatus(http.StatusConflict).
					AssertJSONPath("error.code", httpxadapter.CodeInvalidState)
			})

			t.Run("idempotency_key", func(t *testing.T) {
				env := setupEnv(t, mode)
				var first, second ordercontract.OrderSummary
				env.ta.Post("/v1/orders").
					Header("X-Test-User", "alice").
					Header("X-Test-Tenant", "t1").
					Header("X-Test-Perms", "order:create").
					Header("Idempotency-Key", "idem-001").
					JSON(map[string]any{"sku": "sku-book", "quantity": 2}).
					Do().AssertStatus(http.StatusCreated).Decode(&first)

				env.ta.Post("/v1/orders").
					Header("X-Test-User", "alice").
					Header("X-Test-Tenant", "t1").
					Header("X-Test-Perms", "order:create").
					Header("Idempotency-Key", "idem-001").
					JSON(map[string]any{"sku": "sku-book", "quantity": 2}).
					Do().AssertStatus(http.StatusCreated).Decode(&second)

				if first.ID != second.ID {
					t.Fatalf("idempotent retry returned different IDs: %s vs %s", first.ID, second.ID)
				}
				n, err := env.mod.Repo.CountOutbox(context.Background(), "t1", first.ID, "order.created")
				if err != nil || n != 1 {
					t.Fatalf("expected single outbox row for idempotent retry, got n=%d err=%v", n, err)
				}

				env.ta.Post("/v1/orders").
					Header("X-Test-User", "alice").
					Header("X-Test-Tenant", "t1").
					Header("X-Test-Perms", "order:create").
					Header("Idempotency-Key", "idem-001").
					JSON(map[string]any{"sku": "sku-book", "quantity": 5}).
					Do().AssertStatus(http.StatusConflict).
					AssertJSONPath("error.code", httpxadapter.CodeIdempotencyConflict)
			})

			t.Run("timeout_during_quote_leaves_no_row", func(t *testing.T) {
				env := setupEnv(t, mode)
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				_, err := env.mod.Service.Create(ctx, app.CreateCommand{
					Actor:          app.Actor{Subject: "alice", Tenant: "t1"},
					SKU:            "sku-book",
					Quantity:       1,
					IdempotencyKey: "idem-timeout",
				})
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("expected context.Canceled, got %v", err)
				}
				_, err = env.mod.Repo.FindByIdempotencyKey(context.Background(), "t1", "idem-timeout")
				if !errors.Is(err, domain.ErrNotFound) {
					t.Fatalf("expected no order persisted after canceled quote, got %v", err)
				}
			})
		})
	}
}

func TestGRPCAdapterEquivalence(t *testing.T) {
	env := setupEnv(t, "local")
	tr, err := grpcx.NewTransport(
		grpcx.WithService(env.mod.Service),
		grpcx.WithAddr("127.0.0.1:0"),
		grpcx.WithAuthVerifier(headerVerifier{}),
	)
	if err != nil {
		t.Fatalf("new grpc transport: %v", err)
	}
	addr, err := tr.Bind(context.Background())
	if err != nil {
		t.Fatalf("bind grpc: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = tr.Serve(context.Background())
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tr.Drain(ctx)
		<-done
	})

	conn, err := grpc.NewClient(addr.Addr,
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithDefaultCallOptions(grpc.ForceCodecV2(grpcx.JSONCodec{})),
	)
	if err != nil {
		t.Fatalf("dial grpc: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	// Unauthenticated call is rejected fail-closed.
	var unauthOut ordercontract.OrderSummary
	if err := conn.Invoke(context.Background(), grpcx.MethodCreate, &grpcx.CreateReq{SKU: "sku-book", Quantity: 1}, &unauthOut); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("expected Unauthenticated, got %v", err)
	}

	ctx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(
		"x-test-user", "alice",
		"x-test-tenant", "t1",
		"x-test-perms", "order:create,order:pay,order:cancel",
	))
	var created ordercontract.OrderSummary
	if err := conn.Invoke(ctx, grpcx.MethodCreate, &grpcx.CreateReq{SKU: "sku-book", Quantity: 2}, &created); err != nil {
		t.Fatalf("grpc CreateOrder: %v", err)
	}
	if created.AmountCents != 240000 || created.Status != string(domain.StatusPending) {
		t.Fatalf("unexpected grpc created order: %+v", created)
	}

	var paid ordercontract.OrderSummary
	if err := conn.Invoke(ctx, grpcx.MethodPay, &grpcx.ActionReq{ID: created.ID}, &paid); err != nil {
		t.Fatalf("grpc PayOrder: %v", err)
	}
	if paid.Status != string(domain.StatusPaid) {
		t.Fatalf("expected paid status via grpc, got %+v", paid)
	}

	// Paying again returns AlreadyExists (mapped from KindConflict).
	if err := conn.Invoke(ctx, grpcx.MethodPay, &grpcx.ActionReq{ID: created.ID}, &paid); status.Code(err) != codes.AlreadyExists {
		t.Fatalf("expected AlreadyExists on double pay, got %v", err)
	}

	// Other user in same tenant gets PermissionDenied.
	otherCtx := metadata.NewOutgoingContext(context.Background(), metadata.Pairs(
		"x-test-user", "bob",
		"x-test-tenant", "t1",
		"x-test-perms", "order:create",
	))
	var got ordercontract.OrderSummary
	if err := conn.Invoke(otherCtx, grpcx.MethodGet, &grpcx.ActionReq{ID: created.ID}, &got); status.Code(err) != codes.PermissionDenied {
		t.Fatalf("expected PermissionDenied for non-owner, got %v", err)
	}
}

func TestRestartNoOrderIDCollisionAndPKUniqueNotIdempotency(t *testing.T) {
	ctx := context.Background()
	dsn := "file:" + filepath.Join(t.TempDir(), "restart.db") + "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)"
	db, err := data.NewDB(ctx,
		data.WithDriver("sqlite"),
		data.WithDSN(dsn),
		data.WithMaxOpenConns(4),
		data.WithMaxIdleConns(2),
		data.WithConnMaxLifetime(5*time.Minute),
		data.WithConnMaxIdleTime(time.Minute),
	)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.OnStop(context.Background()) })

	local, err := pricing.NewLocal(pricing.WithCatalog(newCatalog()))
	if err != nil {
		t.Fatalf("local pricing: %v", err)
	}

	// Simulate process restart by constructing two distinct order.Module / app.Service instances on the same DB.
	mod1, err := order.NewModule(ctx, order.WithDB(db.SQL()), order.WithPricing(local))
	if err != nil {
		t.Fatalf("mod1: %v", err)
	}
	mod2, err := order.NewModule(ctx, order.WithDB(db.SQL()), order.WithPricing(local))
	if err != nil {
		t.Fatalf("mod2: %v", err)
	}

	o1, err := mod1.Service.Create(ctx, app.CreateCommand{
		Actor:          app.Actor{Subject: "alice", Tenant: "t1"},
		SKU:            "sku-book",
		Quantity:       1,
		IdempotencyKey: "idem-first",
	})
	if err != nil {
		t.Fatalf("mod1 Create: %v", err)
	}
	o2, err := mod2.Service.Create(ctx, app.CreateCommand{
		Actor:          app.Actor{Subject: "alice", Tenant: "t1"},
		SKU:            "sku-book",
		Quantity:       1,
		IdempotencyKey: "idem-second",
	})
	if err != nil {
		t.Fatalf("mod2 Create collided after restart: %v", err)
	}
	if o1.ID == o2.ID {
		t.Fatalf("expected unique IDs across service restarts, both got %s", o1.ID)
	}

	// Primary key collision must NOT be misclassified as ErrIdempotencyConflict.
	dupPK := *o1
	dupPK.IdempotencyKey = "idem-different"
	err = mod2.Repo.Create(ctx, &dupPK)
	if err == nil {
		t.Fatal("expected error for duplicate primary key")
	}
	if errors.Is(err, domain.ErrIdempotencyConflict) {
		t.Fatalf("PK collision misclassified as ErrIdempotencyConflict: %v", err)
	}
}

type capturePublisher struct {
	msgs []spi.Message
}

func (p *capturePublisher) Publish(_ context.Context, msg spi.Message) error {
	p.msgs = append(p.msgs, msg)
	return nil
}

func TestOrderOutboxRelayAndGetSummary(t *testing.T) {
	const tp = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	ctx := client.W3CTraceBaggagePropagator{}.Extract(t.Context(), map[string]string{"traceparent": tp})
	env := setupEnv(t, "local")
	created, err := env.mod.Service.Create(ctx, app.CreateCommand{
		Actor:          app.Actor{Subject: "alice", Tenant: "t1"},
		SKU:            "sku-book",
		Quantity:       2,
		IdempotencyKey: "relay-1",
	})
	if err != nil {
		t.Fatalf("create order: %v", err)
	}
	summary, err := env.mod.GetSummary(ctx, "t1", created.ID)
	if err != nil {
		t.Fatalf("GetSummary: %v", err)
	}
	if summary.ID != created.ID || summary.Quantity != 2 || summary.Status != string(domain.StatusPending) {
		t.Fatalf("unexpected summary: %+v", summary)
	}

	pub := &capturePublisher{}
	relay, err := outbox.NewRelay(
		outbox.WithClock(env.clock.Now),
		outbox.WithStore(env.mod.Repo.Outbox),
		outbox.WithPublisher(pub),
		outbox.WithPollInterval(10*time.Millisecond),
		outbox.WithBatchSize(10),
	)
	if err != nil {
		t.Fatalf("NewOutboxRelay: %v", err)
	}
	sent, retry, dead, err := relay.Flush(ctx)
	if err != nil || retry != 0 || dead != 0 || sent != 1 || len(pub.msgs) != 1 || pub.msgs[0].Topic != "order.created" {
		t.Fatalf("Flush = (%d, %v), msgs=%+v", sent, err, pub.msgs)
	}
	if m := pub.msgs[0]; m.ID == "" || m.Type != "order.created" || m.Source == "" || m.Subject != created.ID || m.TraceParent != tp || m.Time.IsZero() || m.ContentType != "application/json" {
		t.Fatalf("missing CloudEvents fields: %+v", m)
	}
	sent2, retry, dead, err := relay.Flush(ctx)
	if err != nil || retry != 0 || dead != 0 || sent2 != 0 {
		t.Fatalf("second Flush = (%d, %v), want (0, nil)", sent2, err)
	}
}

type failExpireTx struct {
	err error
}

func (f failExpireTx) WithinTx(_ context.Context, _ func(context.Context) error, _ ...spi.TxOption) error {
	return f.err
}

type stubOutbox struct{}

func (stubOutbox) Write(context.Context, domain.OutboxEvent) error { return nil }

func TestOrderCancelExpirySKUBoundsAndPayTxError(t *testing.T) {
	t.Run("cancel_expired_order_returns_err_expired", func(t *testing.T) {
		env := setupEnv(t, "local")
		var created ordercontract.OrderSummary
		env.ta.Post("/v1/orders").
			Header("X-Test-User", "alice").
			Header("X-Test-Tenant", "t1").
			Header("X-Test-Perms", "order:create,order:cancel").
			JSON(map[string]any{"sku": "sku-book", "quantity": 1}).
			Do().AssertStatus(http.StatusCreated).Decode(&created)

		env.clock.Advance(20 * time.Minute)
		env.ta.Post("/v1/orders/"+created.ID+"/cancel").
			Header("X-Test-User", "alice").
			Header("X-Test-Tenant", "t1").
			Header("X-Test-Perms", "order:cancel").
			Do().AssertStatus(http.StatusConflict).
			AssertJSONPath("error.code", httpxadapter.CodeExpired)

		var after ordercontract.OrderSummary
		env.ta.Get("/v1/orders/"+created.ID).
			Header("X-Test-User", "alice").
			Header("X-Test-Tenant", "t1").
			Do().AssertStatus(http.StatusOK).Decode(&after)
		if after.Status != string(domain.StatusExpired) {
			t.Fatalf("expected expired status after late cancel, got %+v", after)
		}
	})

	t.Run("sku_length_bounds_enforced_in_app_service", func(t *testing.T) {
		env := setupEnv(t, "local")
		tooLong := make([]byte, domain.MaxSKULength+1)
		for i := range tooLong {
			tooLong[i] = 'a'
		}
		for _, sku := range []string{"", "   ", string(tooLong)} {
			_, err := env.mod.Service.Create(t.Context(), app.CreateCommand{
				Actor:    app.Actor{Subject: "alice", Tenant: "t1"},
				SKU:      sku,
				Quantity: 1,
			})
			if !errors.Is(err, domain.ErrInvalidInput) {
				t.Fatalf("Create(sku len=%d) err = %v, want ErrInvalidInput", len(sku), err)
			}
		}
	})

	t.Run("pay_expired_propagates_tx_error", func(t *testing.T) {
		env := setupEnv(t, "local")
		o, err := env.mod.Service.Create(t.Context(), app.CreateCommand{
			Actor:    app.Actor{Subject: "alice", Tenant: "t1"},
			SKU:      "sku-book",
			Quantity: 1,
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		env.clock.Advance(20 * time.Minute)
		txErr := errors.New("tx boom")
		svc, err := app.NewService(
			app.WithRepo(env.mod.Repo),
			app.WithPricing(env.pricing),
			app.WithOutbox(stubOutbox{}),
			app.WithTxManager(failExpireTx{err: txErr}),
			app.WithClock(env.clock.Now),
		)
		if err != nil {
			t.Fatalf("NewService: %v", err)
		}
		_, err = svc.Pay(t.Context(), app.ActionCommand{
			Actor:   app.Actor{Subject: "alice", Tenant: "t1"},
			OrderID: o.ID,
		})
		if !errors.Is(err, txErr) {
			t.Fatalf("Pay on expired order with failing WithinTx = %v, want wrapped %v", err, txErr)
		}
	})
}

func TestOutboxIdempotencyKeyDistinctAcrossLifecycleAndDisabledMode(t *testing.T) {
	t.Run("distinct_keys_per_topic", func(t *testing.T) {
		env := setupEnv(t, "local")
		ctx := t.Context()
		created, err := env.mod.Service.Create(ctx, app.CreateCommand{
			Actor:          app.Actor{Subject: "alice", Tenant: "t1"},
			SKU:            "sku-book",
			Quantity:       1,
			IdempotencyKey: "idem-lifecycle",
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if _, err := env.mod.Service.Pay(ctx, app.ActionCommand{
			Actor:   app.Actor{Subject: "alice", Tenant: "t1"},
			OrderID: created.ID,
		}); err != nil {
			t.Fatalf("Pay: %v", err)
		}
		pub := &capturePublisher{}
		relay, err := outbox.NewRelay(outbox.WithStore(env.mod.Repo.Outbox), outbox.WithPublisher(pub), outbox.WithBatchSize(10))
		if err != nil {
			t.Fatalf("NewRelay: %v", err)
		}
		sent, _, _, err := relay.Flush(ctx)
		if err != nil || sent != 2 || len(pub.msgs) != 2 {
			t.Fatalf("Flush = (%d, %v), len=%d", sent, err, len(pub.msgs))
		}
		var inbox outbox.InboxStore = env.mod.Repo.Outbox
		for _, m := range pub.msgs {
			if m.IdempotencyKey == "" || m.IdempotencyKey == "idem-lifecycle" {
				t.Fatalf("expected lifecycle-scoped idempotency key for %s, got %q", m.Topic, m.IdempotencyKey)
			}
			dup, err := inbox.MarkSeen(ctx, "billing", m.IdempotencyKey, time.Hour)
			if err != nil || dup {
				t.Fatalf("consumer deduplicated distinct event %s (key=%q): dup=%v err=%v", m.Topic, m.IdempotencyKey, dup, err)
			}
		}
	})

	t.Run("with_outbox_disabled_writes_zero_rows", func(t *testing.T) {
		ctx := t.Context()
		db, err := data.NewDB(ctx,
			data.WithDriver("sqlite"),
			data.WithDSN("file:"+filepath.Join(t.TempDir(), "mono.db")+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)"),
			data.WithMaxOpenConns(2),
			data.WithMaxIdleConns(1),
			data.WithConnMaxLifetime(5*time.Minute),
			data.WithConnMaxIdleTime(time.Minute),
		)
		if err != nil {
			t.Fatalf("open db: %v", err)
		}
		t.Cleanup(func() { _ = db.OnStop(context.Background()) })
		local, err := pricing.NewLocal(pricing.WithCatalog(newCatalog()))
		if err != nil {
			t.Fatalf("local pricing: %v", err)
		}
		mod, err := order.NewModule(ctx, order.WithDB(db.SQL()), order.WithPricing(local), order.WithOutboxDisabled())
		if err != nil {
			t.Fatalf("NewModule: %v", err)
		}
		o, err := mod.Service.Create(ctx, app.CreateCommand{
			Actor:    app.Actor{Subject: "alice", Tenant: "t1"},
			SKU:      "sku-book",
			Quantity: 1,
		})
		if err != nil {
			t.Fatalf("Create: %v", err)
		}
		if _, err := mod.Service.Pay(ctx, app.ActionCommand{
			Actor:   app.Actor{Subject: "alice", Tenant: "t1"},
			OrderID: o.ID,
		}); err != nil {
			t.Fatalf("Pay: %v", err)
		}
		var count int
		if err := db.SQL().QueryRowContext(ctx, `SELECT COUNT(1) FROM ggo_outbox`).Scan(&count); err != nil {
			t.Fatalf("count outbox: %v", err)
		}
		if count != 0 {
			t.Fatalf("expected 0 outbox rows with WithOutboxDisabled, got %d", count)
		}
	})
}
