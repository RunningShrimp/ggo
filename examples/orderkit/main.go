// Command orderkit 是生产级组装示例：kit/config → kit/obs → kit/auth →
// kit/jobs → kit/resilience → core.App 全链路装配（docs/roadmap.md Phase 4
// 「完整生产级示例项目」）。单文件演示，端点语义与 examples/order 对齐。
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/RunningShrimp/ggo/core"
	"github.com/RunningShrimp/ggo/kit/auth"
	"github.com/RunningShrimp/ggo/kit/config"
	"github.com/RunningShrimp/ggo/kit/jobs"
	"github.com/RunningShrimp/ggo/kit/obs"
	"github.com/RunningShrimp/ggo/kit/resilience"
)

// AppConfig 生产配置：config.yaml → config.<env>.yaml → ORDERKIT_* 环境变量
// → secretfile 展开（docs/design/02 §2）。
// 环境变量名由 json tag 推导（kit/config.applyEnv）：ORDERKIT_ADMIN_ADDR、
// ORDERKIT_JWT_HMAC_SECRET。缺 json tag 时按字段名小写推导，HMACSecret 会变成
// HMACSECRET——多单词字段必须带 json tag，否则部署清单里的变量名取不到值。
type AppConfig struct {
	Listen string `yaml:"listen" json:"listen" default:":8080"`
	// AdminAddr 是独立管理面（健康探针/指标/pprof），只应绑回环或 Pod IP。
	AdminAddr string `yaml:"adminAddr" json:"adminAddr" default:"127.0.0.1:9091"`
	Env       string `yaml:"env" json:"env" default:"dev"`
	JWT       struct {
		Issuer     string `yaml:"issuer" json:"issuer"`
		Audience   string `yaml:"audience" json:"audience"`
		HMACSecret string `yaml:"hmacSecret" json:"hmacSecret" secret:"true"`
	} `yaml:"jwt" json:"jwt"`
	Jobs struct {
		Concurrency int `yaml:"concurrency" json:"concurrency" default:"4"`
		QueueSize   int `yaml:"queueSize" json:"queueSize" default:"256"`
	} `yaml:"jobs" json:"jobs"`
}

func main() {
	cfg, err := config.Load[AppConfig](
		config.WithEnvPrefix("ORDERKIT"),
		config.WithAllowMissingFile(), // 示例允许无配置文件启动
	)
	if err != nil {
		fatal("config: %v", err)
	}
	app, logger, registry, err := buildOrderkit(cfg)
	if err != nil {
		fatal("assemble: %v", err)
	}
	admin, err := obs.NewAdminServer(
		obs.WithAddr(cfg.AdminAddr),
		obs.WithLogger(logger),
		obs.WithRegistry(registry),
	)
	if err != nil {
		fatal("admin: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	go func() {
		logger.Info("orderkit admin starting", "addr", cfg.AdminAddr)
		if err := admin.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			logger.Error("admin server", "err", err)
		}
	}()
	logger.Info("orderkit starting", "addr", cfg.Listen, "env", cfg.Env)
	runErr := app.Run(ctx)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := admin.Shutdown(shutdownCtx); err != nil {
		logger.Error("admin shutdown", "err", err)
	}
	if runErr != nil && runErr != http.ErrServerClosed {
		fatal("run: %v", runErr)
	}
}

// buildOrderkit 装配生产级全链路（config → obs → jobs → resilience → auth → core.App），
// 供 main 与测试复用（TestExposure 驱动同一装配，docs/roadmap-2027.md 第四节 Spring 行）。
func buildOrderkit(cfg *AppConfig) (*core.App, *slog.Logger, *obs.Registry, error) {
	logger, err := obs.NewLogger(
		obs.WithServiceName("orderkit"), obs.WithEnv(cfg.Env), obs.WithLevel(slog.LevelInfo), obs.WithWriter(os.Stdout),
	)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("obs: %w", err)
	}
	registry := obs.NewRegistry()
	metrics, err := obs.HTTPMetricsMiddleware(obs.HTTPMetricsConfig{
		Registry: registry,
		Route:    routeTemplate,
	})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("metrics: %w", err)
	}
	// 固定为 1 的构建信息：B5 要求入口信号带版本，可与制品摘要对照。
	registry.Gauge("ggo_build_info", "Build info.", "service", "version").Set(1, "orderkit", orderkitVersion)
	worker, err := jobs.NewWorker(jobs.WithConcurrency(cfg.Jobs.Concurrency), jobs.WithQueueSize(cfg.Jobs.QueueSize))
	if err != nil {
		return nil, nil, nil, fmt.Errorf("jobs: %w", err)
	}
	if err := worker.Register("send-coupon", func(ctx context.Context, j jobs.Job) error {
		logger.InfoContext(ctx, "coupon sent", "payload", j.Payload)
		return nil
	}); err != nil {
		return nil, nil, nil, fmt.Errorf("register job: %w", err)
	}
	limiter, err := resilience.RateLimit(resilience.RateLimitConfig{
		KeyFunc: func(r *http.Request) (string, bool) { return r.RemoteAddr, true },
		KeyLimit: resilience.BucketSpec{
			Rate:  10, // 每秒 10 个
			Burst: 20,
		},
		MaxKeys:    10000,
		RetryAfter: 2 * time.Second,
	})
	if err != nil {
		return nil, nil, nil, fmt.Errorf("ratelimit: %w", err)
	}
	verifier, err := auth.NewJWTVerifier(
		auth.WithAlgorithms("HS256"),
		auth.WithHMACSecret([]byte(cfg.JWT.HMACSecret)),
		auth.WithIssuer(cfg.JWT.Issuer),
		auth.WithAudience(cfg.JWT.Audience),
	)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("auth: %w", err)
	}

	order := &orderService{logger: logger, worker: worker}
	app, err := core.NewApp(
		core.WithAddr(cfg.Listen),
		core.WithLogger(logger),
		core.WithModules(order, worker),
		// 顺序：暴露面白名单 → 入口指标 → 限流。诊断面在业务端口一律 404。
		core.WithMiddleware(exposureWhitelist, metrics, limiter),
		core.WithAuthVerifier(verifier),
		core.WithSecuritySchemes(core.SecurityScheme{Name: "orderkit-jwt", Type: "http", Scheme: "bearer", BearerFormat: "JWT", Description: "登录后持 JWT 调用：请求头 Authorization: Bearer <token>"}),
		core.WithServiceInfo("orderkit", orderkitVersion),
	)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("app: %w", err)
	}
	return app, logger, registry, nil
}

const orderkitVersion = "1.0.0"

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
// 独立回环端口的 obs.AdminServer，不与业务入口混布（docs/roadmap-2027.md 第四节）。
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

// ---- 领域模块：端点注册 + 事务式创建 + 异步发券 ----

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
	worker *jobs.Worker
}

func (s *orderService) Name() string { return "orderkit.orders" }

// Routes 在启动期由 App 调用：声明式注册端点（显式鉴权策略）。
func (s *orderService) Routes(r *core.Router) {
	core.Post(r, "/v1/orders", s.create, core.RequireAuth())
	core.Get(r, "/v1/orders", s.list, core.Public())
}

func (s *orderService) create(c *core.Context, req *orderReq) (*orderResp, error) {
	s.logger.InfoContext(c.Context(), "order created", "sku", req.SKU, "qty", req.Qty)
	if err := s.worker.Enqueue(c.Context(), jobs.Job{
		Type:    "send-coupon",
		Payload: req.SKU,
		Timeout: 5 * time.Second,
	}); err != nil {
		// 有界队列满：显式背压（503 + Retry-After），绝不阻塞请求。
		return nil, core.NewError(core.KindUnavailable, "BACKPRESSURE",
			"order queue is full; retry shortly")
	}
	return &orderResp{OK: true, SKU: req.SKU}, nil
}

func (s *orderService) list(c *core.Context, _ *struct{}) (*[]string, error) {
	s.logger.DebugContext(c.Context(), "list orders")
	empty := []string{}
	return &empty, nil
}

func fatal(f string, a ...any) {
	fmt.Fprintf(os.Stderr, "orderkit: "+f+"\n", a...)
	os.Exit(2)
}
