// Command devshop runs the two read-only services paired with compose.yaml.
// Both bind to loopback. The order endpoint quotes availability without reserving stock.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"

	otelobs "github.com/RunningShrimp/ggo/contrib/obs/otel"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/kit/obs"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
)

type lookup struct {
	SKU string `query:"sku" validate:"required,max=64"`
}
type stock struct {
	Units int `json:"units"`
}
type order struct {
	SKU      string `json:"sku" validate:"required,max=64"`
	Quantity int    `json:"quantity" validate:"min=1"`
}
type result struct {
	Accepted bool `json:"accepted"`
}

func service(
	name, addr, upstream string,
	p *otelobs.Provider,
	inventory func(context.Context, string) (int, error),
) (*httpx.Server, error) {
	s, err := httpx.New(
		httpx.WithName(name),
		httpx.WithAddr(addr),
		httpx.WithMiddleware(p.Middleware()),
		httpx.WithTraceExtractor(p.TraceExtractor()),
	)
	if err != nil {
		return nil, err
	}
	switch name {
	case "inventory-svc":
		httpx.Get(s, "/v1/stock", func(ctx context.Context, q lookup) (stock, error) {
			units, err := inventory(ctx, q.SKU)
			return stock{units}, err
		}, httpx.Public())
	case "order-svc":
		client := http.Client{
			Timeout:   3 * time.Second,
			Transport: p.WrapRoundTripper(&http.Transport{}),
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		}
		httpx.Post(s, "/v1/orders", func(ctx context.Context, o order) (result, error) {
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, upstream+"/v1/stock?sku="+url.QueryEscape(o.SKU), nil)
			if err != nil {
				return result{}, err
			}
			res, err := client.Do(req)
			if err != nil {
				return result{}, fmt.Errorf("inventory: %w", err)
			}
			defer res.Body.Close()
			if res.StatusCode != 200 {
				return result{}, fmt.Errorf("inventory returned HTTP %d", res.StatusCode)
			}
			var item stock
			if err = json.NewDecoder(io.LimitReader(res.Body, 4096)).Decode(&item); err != nil {
				return result{}, err
			}
			return result{item.Units >= o.Quantity}, nil
		}, httpx.Public(), httpx.SuccessStatus(http.StatusCreated))
	default:
		return nil, errors.New("expected order-svc or inventory-svc")
	}
	return s, s.Build()
}

func run(ctx context.Context) (runErr error) {
	name, addr := os.Getenv("OTEL_SERVICE_NAME"), os.Getenv("GGO_DEV_HTTP_ADDR")
	if os.Getenv("GGO_DEV_TRACE_INSPECT") != "1" || !strings.HasPrefix(addr, "127.0.0.1:") {
		return errors.New("run devshop on loopback with GGO_DEV_TRACE_INSPECT=1 (see make dev-up)")
	}
	pool, err := pgxpool.New(ctx, os.Getenv("DATABASE_URL"))
	if err != nil {
		return err
	}
	defer pool.Close()
	ping, cancel := context.WithTimeout(ctx, 5*time.Second)
	err = pool.Ping(ping)
	cancel()
	if err != nil {
		return fmt.Errorf("postgres not ready: %w", err)
	}
	exp, err := otlptracehttp.New(ctx, otlptracehttp.WithTimeout(3*time.Second))
	if err != nil {
		return err
	}
	p, err := otelobs.NewProvider(ctx, otelobs.WithServiceName(name), otelobs.WithExporter(exp))
	if err != nil {
		return err
	}
	defer func() { runErr = errors.Join(runErr, p.OnStop(context.WithoutCancel(ctx))) }()
	hr, err := host.NewHealthRunner(host.WithHealthComponents(p))
	if err != nil {
		return err
	}
	var hostRef atomic.Pointer[host.Host]
	admin, err := obs.NewAdminServer(
		obs.WithAdminAddr(os.Getenv("GGO_DEV_ADMIN_ADDR")),
		obs.WithHealthRunner(hr),
		obs.WithReadinessGate(func() bool {
			h := hostRef.Load()
			return h != nil && h.Ready()
		}),
	)
	if err != nil {
		return err
	}
	s, err := service(name, addr, "http://127.0.0.1:28081", p, func(ctx context.Context, sku string) (int, error) {
		var n int
		err := pool.QueryRow(ctx, "SELECT CASE WHEN $1::text = 'shrimp' THEN 12 ELSE 0 END", sku).Scan(&n)
		return n, err
	})
	if err != nil {
		return err
	}
	h, err := host.New(
		host.WithHealthRunner(hr),
		host.WithComponents(p),
		host.WithTransports(s, admin),
		host.WithShutdownTimeout(6*time.Second),
	)
	if err != nil {
		return err
	}
	hostRef.Store(h)
	return h.Run(ctx)
}

func main() {
	if err := run(context.Background()); err != nil {
		slog.Error("devshop failed", "err", err)
		os.Exit(1)
	}
}
