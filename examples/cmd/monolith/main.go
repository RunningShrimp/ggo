// Command monolith wires the Clean Arch order module with in-process pricing,
// SQLite persistence, httpx transport, Prometheus metrics, OpenAPI docs,
// optional YAML config source, and the corpdemo internal SDK bundle.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	_ "modernc.org/sqlite"

	"github.com/RunningShrimp/ggo/contrib/config/yaml"
	promobs "github.com/RunningShrimp/ggo/contrib/obs/prom"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/adapter/pricing"
	"github.com/RunningShrimp/ggo/examples/internal/sdk/corpdemo"
	"github.com/RunningShrimp/ggo/kit/auth"
	"github.com/RunningShrimp/ggo/kit/data"
	"github.com/RunningShrimp/ggo/kit/obs"
	"github.com/RunningShrimp/ggo/kit/openapi"
)

const (
	serviceVersion = "1.8.0"
	demoAPIKey     = "monolith-demo-key"
	demoCorpToken  = "demo-internal-token-1234"
)

func resolveSecret(envName, provided, demoValue string, demo bool) (string, error) {
	if provided = strings.TrimSpace(provided); provided != "" {
		return provided, nil
	}
	if demo {
		return demoValue, nil
	}
	return "", errors.New("monolith: " + envName + " is required (or pass --demo for local demo secrets)")
}

func main() {
	demo := flag.Bool(
		"demo",
		false,
		"allow built-in demo API key and internal token when env vars are unset (local demo only)",
	)
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := run(ctx, logger, *demo); err != nil {
		logger.Error("monolith exited", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger, demo bool) error {
	apiKey, err := resolveSecret("MONOLITH_API_KEY", os.Getenv("MONOLITH_API_KEY"), demoAPIKey, demo)
	if err != nil {
		return err
	}
	corpToken, err := resolveSecret("CORPDEMO_TOKEN", os.Getenv("CORPDEMO_TOKEN"), demoCorpToken, demo)
	if err != nil {
		return err
	}
	missingDemoEnv := strings.TrimSpace(os.Getenv("MONOLITH_API_KEY")) == "" ||
		strings.TrimSpace(os.Getenv("CORPDEMO_TOKEN")) == ""
	if demo && missingDemoEnv {
		logger.Warn("using built-in demo secrets; do not use --demo in production")
	}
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
	ownedByHost := false
	defer func() {
		if !ownedByHost {
			_ = db.OnStop(context.WithoutCancel(ctx))
		}
	}()
	corp, err := corpdemo.New(corpdemo.WithToken(corpToken))
	if err != nil {
		return err
	}
	logger.Info("corpdemo configured", "cfg", corp.RedactedConfig())

	localPricing, err := pricing.NewLocal()
	if err != nil {
		return err
	}
	mod, err := order.NewModule(ctx, order.WithDB(db.SQL()), order.WithPricing(localPricing), order.WithOutboxDisabled())
	if err != nil {
		return err
	}
	pm, err := promobs.NewMetrics()
	if err != nil {
		return err
	}
	verifier, err := auth.NewAPIKeyVerifier(auth.WithKey(auth.APIKeyEntry{
		Key:     apiKey,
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
		httpx.WithMiddleware(pm.Middleware()),
	)
	if err != nil {
		return err
	}
	mod.Routes(srv)
	docs, err := openapi.NewHandler(
		openapi.WithServer(srv),
		openapi.WithTitle("gGo Order Monolith"),
		openapi.WithVersion(serviceVersion),
	)
	if err != nil {
		return err
	}
	srv.Raw(http.MethodGet, "/docs", docs, httpx.RequireAuth())
	srv.Raw(http.MethodGet, "/docs/", docs, httpx.RequireAuth())
	if err := srv.Build(); err != nil {
		return err
	}

	hr, err := host.NewHealthRunner(host.WithHealthLogger(logger), host.WithHealthComponents(db, corp, srv))
	if err != nil {
		return err
	}
	var hostRef atomic.Pointer[host.Host]
	admin, err := obs.NewAdminServer(
		obs.WithHealthRunner(hr),
		obs.WithReadinessGate(func() bool {
			h := hostRef.Load()
			return h != nil && h.Ready()
		}),
		obs.WithAdminAddr("127.0.0.1:9091"),
		obs.WithAdminLogger(logger),
		obs.WithMetricsHandler(pm.Handler()),
	)
	if err != nil {
		return err
	}
	hOpts := []host.Option{
		host.WithHealthRunner(hr),
		host.WithLogger(logger),
		host.WithComponents(db, corp),
		host.WithTransports(srv, admin),
	}
	if cfgFile := os.Getenv("MONOLITH_CONFIG_FILE"); cfgFile != "" {
		abs, err := filepath.Abs(cfgFile)
		if err != nil {
			return err
		}
		src, err := yaml.NewFileSource(yaml.WithRoot(filepath.Dir(abs)), yaml.WithFile(filepath.Base(abs)))
		if err != nil {
			return err
		}
		hOpts = append(
			hOpts,
			host.WithConfigSource(src),
			host.WithConfigHandler(func(c context.Context, ev spi.ConfigEvent) error {
				logger.InfoContext(c, "yaml config loaded", "bytes", len(ev.Data), "version", ev.Version)
				return nil
			}),
		)
	}
	h, err := host.New(hOpts...)
	if err != nil {
		return err
	}
	ownedByHost = true
	hostRef.Store(h)
	return h.Run(ctx)
}
