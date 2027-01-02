// Command order-svc wires the EXACT SAME order/domain and order/app packages
// with remote HTTP pricing, gRPC transport, OTel tracing, Prometheus metrics,
// OpenAPI docs, OutboxRelay (optional NATS broker), and optional Nacos config/registry.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nacos-group/nacos-sdk-go/v2/common/constant"
	"go.opentelemetry.io/otel/propagation"
	_ "modernc.org/sqlite"

	natsbroker "github.com/RunningShrimp/ggo/contrib/broker/nats"
	nacosconfig "github.com/RunningShrimp/ggo/contrib/nacos/config"
	nacosregistry "github.com/RunningShrimp/ggo/contrib/nacos/registry"
	otelobs "github.com/RunningShrimp/ggo/contrib/obs/otel"
	promobs "github.com/RunningShrimp/ggo/contrib/obs/prom"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/adapter/grpcx"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/adapter/pricing"
	"github.com/RunningShrimp/ggo/kit/auth"
	"github.com/RunningShrimp/ggo/kit/data"
	"github.com/RunningShrimp/ggo/kit/obs"
	"github.com/RunningShrimp/ggo/kit/openapi"
	"github.com/RunningShrimp/ggo/kit/outbox"
	"github.com/RunningShrimp/ggo/kit/resilience"
)

type logPublisher struct{ logger *slog.Logger }

func (p logPublisher) Publish(ctx context.Context, msg spi.Message) error {
	p.logger.InfoContext(ctx, "outbox event published (noop)", "topic", msg.Topic, "key", msg.Key)
	return nil
}

const (
	serviceVersion = "1.8.0"
	demoAPIKey     = "order-svc-demo-key"
)

func resolveAPIKey(provided string, demo bool) (string, error) {
	if provided = strings.TrimSpace(provided); provided != "" {
		return provided, nil
	}
	if demo {
		return demoAPIKey, nil
	}
	return "", errors.New("order-svc: ORDER_SVC_API_KEY is required (or pass --demo for local demo key)")
}

func resolveNATSURL(provided string, demo bool) (string, error) {
	if provided = strings.TrimSpace(provided); provided != "" {
		return provided, nil
	}
	if demo {
		return "", nil
	}
	return "", errors.New("order-svc: NATS_URL is required (or pass --demo for noop log publisher)")
}

func main() {
	demo := flag.Bool("demo", false, "allow built-in demo API key when ORDER_SVC_API_KEY is unset (local demo only)")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	if err := run(ctx, logger, *demo); err != nil {
		logger.Error("order-svc exited", "err", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger, demo bool) error {
	apiKey, err := resolveAPIKey(os.Getenv("ORDER_SVC_API_KEY"), demo)
	if err != nil {
		return err
	}
	if demo && strings.TrimSpace(os.Getenv("ORDER_SVC_API_KEY")) == "" {
		logger.Warn("using built-in demo API key; do not use --demo in production")
	}
	natsURL, err := resolveNATSURL(os.Getenv("NATS_URL"), demo)
	if err != nil {
		return err
	}
	pricingURL := os.Getenv("PRICING_SERVICE_URL")
	if pricingURL == "" {
		pricingURL = "http://127.0.0.1:8081"
	}
	otelProvider, err := otelobs.NewProvider(ctx, otelobs.WithServiceName("order-svc"))
	if err != nil {
		return err
	}
	ownedByHost := false
	defer func() {
		if !ownedByHost {
			_ = otelProvider.OnStop(context.WithoutCancel(ctx))
		}
	}()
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
	defer func() {
		if !ownedByHost {
			_ = db.OnStop(context.WithoutCancel(ctx))
		}
	}()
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
	mod, err := order.NewModule(ctx,
		order.WithDB(db.SQL()),
		order.WithPricing(remotePricing),
		order.WithTraceInjector(func(ctx context.Context, headers map[string]string) {
			otelProvider.Propagator().Inject(ctx, propagation.MapCarrier(headers))
		}),
	)
	if err != nil {
		return err
	}
	pm, err := promobs.NewMetrics(promobs.WithTraceExtractor(otelProvider.TraceExtractor()))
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
	httpSrv, err := httpx.New(
		httpx.WithName("order-http"),
		httpx.WithAddr("127.0.0.1:8080"),
		httpx.WithLogger(logger),
		httpx.WithAuthVerifier(verifier),
		httpx.WithErrorMapper(order.ErrorMapper),
		httpx.WithTraceExtractor(otelProvider.TraceExtractor()),
		httpx.WithMiddleware(otelProvider.Middleware(), pm.Middleware()),
	)
	if err != nil {
		return err
	}
	mod.Routes(httpSrv)
	docs, err := openapi.NewHandler(
		openapi.WithServer(httpSrv),
		openapi.WithTitle("gGo Order Service"),
		openapi.WithVersion(serviceVersion),
	)
	if err != nil {
		return err
	}
	httpSrv.Raw(http.MethodGet, "/docs", docs, httpx.RequireAuth())
	httpSrv.Raw(http.MethodGet, "/docs/", docs, httpx.RequireAuth())
	if err := httpSrv.Build(); err != nil {
		return err
	}
	grpcSrv, err := grpcx.NewTransport(
		grpcx.WithService(mod.Service),
		grpcx.WithAddr("127.0.0.1:9090"),
		grpcx.WithAuthVerifier(verifier),
	)
	if err != nil {
		return err
	}

	transports := []host.Transport{httpSrv, grpcSrv}
	var pub spi.Publisher
	if natsURL != "" {
		broker, err := natsbroker.New(natsbroker.WithURL(natsURL), natsbroker.WithLogger(logger))
		if err != nil {
			return err
		}
		pub = broker
		transports = append(transports, broker)
	} else {
		logger.Warn("using noop log outbox publisher; do not use --demo in production")
		pub = logPublisher{logger: logger}
	}
	worker, err := outbox.NewRelay(outbox.WithStore(mod.Repo.Outbox), outbox.WithPublisher(pub), outbox.WithLogger(logger))
	if err != nil {
		return err
	}
	relay, err := worker.AsTransport("order-outbox-relay", 10*time.Second)
	if err != nil {
		return err
	}
	transports = append(transports, relay)
	components := []host.Component{otelProvider, db}
	hOpts := []host.Option{host.WithLogger(logger)}
	if addrs := strings.TrimSpace(os.Getenv("NACOS_ADDRS")); addrs != "" {
		servers := parseNacosServers(addrs)
		if len(servers) == 0 {
			return errors.New("order-svc: NACOS_ADDRS contains no valid server addresses")
		}
		reg, err := nacosregistry.New(nacosregistry.WithNamespace("public"), nacosregistry.WithServerConfigs(servers))
		if err != nil {
			return err
		}
		cfgSrc, err := nacosconfig.New(
			nacosconfig.WithDataID("order-svc.yaml"),
			nacosconfig.WithGroup("DEFAULT_GROUP"),
			nacosconfig.WithServerConfigs(servers),
		)
		if err != nil {
			return err
		}
		components = append(components, reg, cfgSrc)
		hOpts = append(hOpts,
			host.WithRegistry(reg, spi.ServiceInstance{Name: "order-svc", Version: serviceVersion}),
			host.WithConfigSource(cfgSrc),
			host.WithConfigHandler(func(c context.Context, ev spi.ConfigEvent) error {
				logger.InfoContext(c, "nacos config event", "bytes", len(ev.Data), "version", ev.Version)
				return nil
			}),
		)
	}
	healthOpts := []host.HealthOption{host.WithHealthLogger(logger), host.WithHealthComponents(components...)}
	for _, tr := range transports {
		healthOpts = append(healthOpts, host.WithHealthComponents(tr))
	}
	hr, err := host.NewHealthRunner(healthOpts...)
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
	transports = append(transports, admin)
	hOpts = append(
		hOpts,
		host.WithHealthRunner(hr),
		host.WithComponents(components...),
		host.WithTransports(transports...),
	)
	h, err := host.New(hOpts...)
	if err != nil {
		return err
	}
	ownedByHost = true
	hostRef.Store(h)
	return h.Run(ctx)
}

func parseNacosServers(raw string) []constant.ServerConfig {
	var out []constant.ServerConfig
	for part := range strings.SplitSeq(raw, ",") {
		hostPort := strings.TrimSpace(part)
		if hostPort == "" {
			continue
		}
		h, pStr, err := net.SplitHostPort(hostPort)
		if err != nil {
			out = append(out, *constant.NewServerConfig(hostPort, 8848))
			continue
		}
		p, err := strconv.ParseUint(pStr, 10, 64)
		if err != nil {
			continue
		}
		out = append(out, *constant.NewServerConfig(h, p))
	}
	return out
}
