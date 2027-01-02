// Command orderkit 是生产级组装示例：kit/config → kit/obs → kit/auth →
// kit/jobs → kit/resilience → core/host + core/httpx 全链路装配。
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/kit/auth"
	"github.com/RunningShrimp/ggo/kit/config"
	"github.com/RunningShrimp/ggo/kit/jobs"
	"github.com/RunningShrimp/ggo/kit/obs"
	"github.com/RunningShrimp/ggo/kit/resilience"
)

const orderkitVersion = "1.0.0"

// AppConfig 生产配置：config.json → config.<env>.json → ORDERKIT_* 环境变量
// → secretfile 展开。
type AppConfig struct {
	Listen string `json:"listen" default:":8080"`
	// AdminAddr 是独立管理面（健康探针/指标/pprof），只应绑回环或 Pod IP。
	AdminAddr string `json:"adminAddr" default:"127.0.0.1:9091"`
	Env       string `json:"env" default:"dev"`
	APIKey    string `json:"apiKey" secret:"true"`
	Jobs      struct {
		Concurrency int `json:"concurrency" default:"4"`
		QueueSize   int `json:"queueSize" default:"256"`
	} `json:"jobs"`
}

func main() {
	cfg, err := config.Load[AppConfig](
		config.WithEnvPrefix("ORDERKIT"),
		config.WithAllowMissingFile(), // 示例允许无配置文件启动
	)
	if err != nil {
		fatal("config: %v", err)
	}
	h, _, _, _, err := buildOrderkit(cfg)
	if err != nil {
		fatal("assemble: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := h.Run(ctx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		fatal("run: %v", err)
	}
}

// entryMetrics records low-cardinality entry counts for the sample's admin /metrics endpoint.
type entryMetrics struct {
	get2xx  atomic.Int64
	post4xx atomic.Int64
}

func (m *entryMetrics) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sw := &statusCapture{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(sw, r)
		route := routeTemplate(r)
		if route != "/v1/orders" {
			return
		}
		if r.Method == http.MethodGet && sw.status >= 200 && sw.status < 300 {
			m.get2xx.Add(1)
		} else if r.Method == http.MethodPost && sw.status >= 400 && sw.status < 500 {
			m.post4xx.Add(1)
		}
	})
}

func (m *entryMetrics) render() string {
	return fmt.Sprintf(
		"ggo_http_requests_total{method=\"GET\",route=\"/v1/orders\",status_class=\"2xx\"} %d\n"+
			"ggo_http_requests_total{method=\"POST\",route=\"/v1/orders\",status_class=\"4xx\"} %d\n"+
			"ggo_build_info{service=\"orderkit\",version=\"%s\"} 1\n",
		m.get2xx.Load(), m.post4xx.Load(), orderkitVersion,
	)
}

func (m *entryMetrics) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	_, _ = w.Write([]byte(m.render()))
}

type statusCapture struct {
	http.ResponseWriter
	status int
}

func (s *statusCapture) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *statusCapture) WriteHeader(code int) {
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		s.ResponseWriter.WriteHeader(code)
		return
	}
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

// buildOrderkit 装配生产级全链路（config → obs → jobs → resilience → auth → httpx/host），
// 供 main 与测试复用（TestExposure 驱动同一装配）。
func buildOrderkit(cfg *AppConfig) (*host.Host, *httpx.Server, *obs.AdminServer, *entryMetrics, error) {
	logger, err := obs.NewLogger(
		obs.WithServiceName("orderkit"), obs.WithEnv(cfg.Env), obs.WithLevel(slog.LevelInfo), obs.WithWriter(os.Stdout),
	)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("obs: %w", err)
	}
	metrics := &entryMetrics{}
	pool, err := jobs.NewPool(
		jobs.WithName("orderkit-jobs"),
		jobs.WithConcurrency(cfg.Jobs.Concurrency),
		jobs.WithQueueSize(cfg.Jobs.QueueSize),
	)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("jobs: %w", err)
	}
	if err := pool.Register("send-coupon", func(ctx context.Context, j jobs.Job) error {
		logger.InfoContext(ctx, "coupon sent", "payload", string(j.Payload))
		return nil
	}); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("register job: %w", err)
	}
	lim, err := resilience.NewLocalLimiter(
		resilience.WithKeyLimit(10, 20),
		resilience.WithMaxKeys(10000),
	)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("limiter: %w", err)
	}
	limiterMW, err := resilience.RateLimit(lim, func(r *http.Request) (string, bool) {
		return resilience.ClientIP(r, nil), true
	})
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("ratelimit: %w", err)
	}
	verifier, err := auth.NewAPIKeyVerifier(
		auth.WithKey(auth.APIKeyEntry{
			Key:     cfg.APIKey,
			Subject: "orderkit-client",
			Perms:   []string{"order:create"},
		}),
	)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("auth: %w", err)
	}
	srv, err := httpx.New(
		httpx.WithName("orderkit"),
		httpx.WithAddr(cfg.Listen),
		httpx.WithLogger(logger),
		httpx.WithAuthVerifier(verifier),
		// 顺序：暴露面白名单 → 入口指标 → 限流。诊断面在业务端口一律 404。
		httpx.WithMiddleware(exposureWhitelist, metrics.middleware, limiterMW),
	)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("httpx: %w", err)
	}
	(&orderService{logger: logger, pool: pool}).Routes(srv)
	if err := srv.Build(); err != nil {
		return nil, nil, nil, nil, fmt.Errorf("httpx build: %w", err)
	}
	hr, err := host.NewHealthRunner(
		host.WithHealthLogger(logger),
		host.WithHealthComponents(srv, pool),
	)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("health: %w", err)
	}
	var hostRef atomic.Pointer[host.Host]
	admin, err := obs.NewAdminServer(
		obs.WithAdminAddr(cfg.AdminAddr),
		obs.WithAdminLogger(logger),
		obs.WithHealthRunner(hr),
		obs.WithReadinessGate(func() bool {
			h := hostRef.Load()
			return h != nil && h.Ready()
		}),
		obs.WithMetricsHandler(metrics),
	)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("admin: %w", err)
	}
	h, err := host.New(
		host.WithLogger(logger),
		host.WithHealthRunner(hr),
		host.WithTransports(srv, pool, admin),
	)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("host: %w", err)
	}
	hostRef.Store(h)
	return h, srv, admin, metrics, nil
}

// routeTemplate 把请求映射到低基数路由模板：指标标签绝不能带业务 ID。
func routeTemplate(r *http.Request) string {
	switch r.URL.Path {
	case "/v1/orders", "/healthz", "/readyz":
		return r.URL.Path
	}
	return ""
}

// exposureWhitelist 样例外层标准 Handler 组合：以显式路径白名单暴露业务服务。
// 业务前缀 /v1/ 与系统探针 /healthz、/readyz 直通内核；其余路径（含 /docs、
// /docs/openapi.json、/metrics、/debug/pprof/ 等诊断面）一律 404。管理端点走
// 独立回环端口的 obs.AdminServer，不与业务入口混布。
func exposureWhitelist(next http.Handler) http.Handler {
	allowed := func(p string) bool {
		return strings.HasPrefix(p, "/v1/") || p == "/healthz" || p == "/readyz"
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if allowed(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		http.NotFound(w, r)
	})
}

// ---- 领域模块：端点注册 + 异步发券 ----

type orderReq struct {
	SKU string `json:"sku" validate:"required,min=1,max=64"`
	Qty int    `json:"qty" validate:"required,min=1,max=100"`
}

type orderResp struct {
	OK  bool   `json:"ok"`
	SKU string `json:"sku"`
}

type orderService struct {
	logger *slog.Logger
	pool   *jobs.Pool
}

// Routes 在启动期注册端点（显式鉴权策略）。
func (s *orderService) Routes(srv *httpx.Server) {
	httpx.Post(srv, "/v1/orders", s.create, httpx.RequirePerm("order:create"))
	httpx.Get(srv, "/v1/orders", s.list, httpx.Public())
}

func (s *orderService) create(ctx context.Context, req orderReq) (orderResp, error) {
	s.logger.InfoContext(ctx, "order created", "sku", req.SKU, "qty", req.Qty)
	if err := s.pool.Enqueue(ctx, jobs.Job{
		Type:    "send-coupon",
		Payload: []byte(req.SKU),
		Timeout: 5 * time.Second,
	}); err != nil {
		// 有界队列满：显式背压（503），绝不阻塞请求。
		return orderResp{}, contract.NewError(contract.KindUnavailable, "BACKPRESSURE",
			"order queue is full; retry shortly")
	}
	return orderResp{OK: true, SKU: req.SKU}, nil
}

func (s *orderService) list(ctx context.Context, _ httpx.Empty) ([]string, error) {
	s.logger.DebugContext(ctx, "list orders")
	return []string{}, nil
}

func fatal(f string, a ...any) {
	fmt.Fprintf(os.Stderr, "orderkit: "+f+"\n", a...)
	os.Exit(2)
}
