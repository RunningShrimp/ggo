// Command monolith wires the Clean Arch order module with in-process pricing,
// SQLite persistence, httpx transport, and the corpdemo internal SDK bundle.
package main

import (
	"context"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	_ "modernc.org/sqlite"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/adapter/pricing"
	"github.com/RunningShrimp/ggo/examples/internal/sdk/corpdemo"
	"github.com/RunningShrimp/ggo/kit/auth"
	"github.com/RunningShrimp/ggo/kit/data"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := run(ctx, logger); err != nil {
		logger.Error("monolith exited", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger) error {
	db, err := data.NewDB(ctx,
		data.WithDriver("sqlite"),
		data.WithDSN("file:monolith.db?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)"),
		data.WithMaxOpenConns(4),
		data.WithMaxIdleConns(2),
		data.WithConnMaxLifetime(30*time.Minute),
		data.WithConnMaxIdleTime(5*time.Minute),
	)
	if err != nil {
		return err
	}
	corp, err := corpdemo.New(corpdemo.WithToken("demo-internal-token-1234"))
	if err != nil {
		return err
	}
	logger.Info("corpdemo configured", "cfg", corp.RedactedConfig())

	localPricing, err := pricing.NewLocal()
	if err != nil {
		return err
	}
	mod, err := order.NewModule(ctx, order.WithDB(db.SQL()), order.WithPricing(localPricing))
	if err != nil {
		return err
	}
	verifier, err := auth.NewAPIKeyVerifier(auth.WithKey(auth.APIKeyEntry{
		Key:     "monolith-demo-key",
		Subject: "demo-user",
		Tenant:  "tenant-a",
		Perms:   []string{"order:create", "order:pay", "order:cancel"},
	}))
	if err != nil {
		return err
	}
	srv, err := httpx.New(
		httpx.WithName("order-monolith"),
		httpx.WithAddr("127.0.0.1:8080"),
		httpx.WithLogger(logger),
		httpx.WithAuthVerifier(verifier),
		httpx.WithErrorMapper(order.ErrorMapper),
	)
	if err != nil {
		return err
	}
	mod.Routes(srv)
	if err := srv.Build(); err != nil {
		return err
	}
	h, err := host.New(
		host.WithLogger(logger),
		host.WithComponents(db, corp),
		host.WithTransports(srv),
	)
	if err != nil {
		return err
	}
	return h.Run(ctx)
}
