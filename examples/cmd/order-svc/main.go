// Command order-svc wires the EXACT SAME order/domain and order/app packages
// with remote HTTP pricing (kit/resilience.OutboundRoundTripper), gRPC transport
// (contrib/transport/grpc), and OpenTelemetry tracing (contrib/obs/otel).
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "modernc.org/sqlite"

	otelobs "github.com/RunningShrimp/ggo/contrib/obs/otel"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/adapter/pricing"
	"github.com/RunningShrimp/ggo/kit/auth"
	"github.com/RunningShrimp/ggo/kit/data"
	"github.com/RunningShrimp/ggo/kit/resilience"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := run(ctx, logger); err != nil {
		logger.Error("order-svc exited", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger) error {
	pricingURL := os.Getenv("PRICING_SERVICE_URL")
	if pricingURL == "" {
		pricingURL = "http://127.0.0.1:8081"
	}
	otelProvider, err := otelobs.NewProvider(ctx, otelobs.WithServiceName("order-svc"))
	if err != nil {
		return err
	}
	db, err := data.NewDB(ctx,
		data.WithDriver("sqlite"),
		data.WithDSN("file:order-svc.db?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)"),
		data.WithMaxOpenConns(8),
		data.WithMaxIdleConns(4),
		data.WithConnMaxLifetime(30*time.Minute),
		data.WithConnMaxIdleTime(5*time.Minute),
	)
	if err != nil {
		return err
	}
	breaker, err := resilience.NewCircuitBreaker(
		resilience.WithBreakerName("pricing-remote"),
		resilience.WithFailureThreshold(5),
		resilience.WithOpenTimeout(10*time.Second),
	)
	if err != nil {
		return err
	}
	remotePricing, err := pricing.NewRemote(
		pricing.WithBaseURL(pricingURL),
		pricing.WithTransport(otelProvider.WrapRoundTripper(nil)),
		pricing.WithBreaker(breaker),
	)
	if err != nil {
		return err
	}
	mod, err := order.NewModule(ctx, order.WithDB(db.SQL()), order.WithPricing(remotePricing))
	if err != nil {
		return err
	}
	verifier, err := auth.NewAPIKeyVerifier(auth.WithKey(auth.APIKeyEntry{
		Key:     "order-svc-demo-key",
		Subject: "demo-user",
		Tenant:  "tenant-a",
		Perms:   []string{"order:create", "order:pay", "order:cancel"},
	}))
	if err != nil {
		return err
	}
	httpSrv, err := httpx.New(
		httpx.WithName("order-http"),
		httpx.WithAddr("127.0.0.1:8080"),
		httpx.WithLogger(logger),
		httpx.WithAuthVerifier(verifier),
		httpx.WithErrorMapper(order.ErrorMapper),
		httpx.WithTraceExtractor(otelProvider.TraceExtractor()),
		httpx.WithMiddleware(otelProvider.Middleware()),
	)
	if err != nil {
		return err
	}
	mod.Routes(httpSrv)
	if err := httpSrv.Build(); err != nil {
		return err
	}
	grpcSrv, err := mod.NewGRPCTransport("127.0.0.1:9090", verifier)
	if err != nil {
		return err
	}
	h, err := host.New(
		host.WithLogger(logger),
		host.WithComponents(otelProvider, db),
		host.WithTransports(httpSrv, grpcSrv),
	)
	if err != nil {
		return err
	}
	return h.Run(ctx)
}
