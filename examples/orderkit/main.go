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
	"syscall"
	"time"

	"github.com/ggo-framework/ggo/core"
	"github.com/ggo-framework/ggo/kit/auth"
	"github.com/ggo-framework/ggo/kit/config"
	"github.com/ggo-framework/ggo/kit/jobs"
	"github.com/ggo-framework/ggo/kit/obs"
	"github.com/ggo-framework/ggo/kit/resilience"
)

// AppConfig 生产配置：config.yaml → config.<env>.yaml → ORDERKIT_* 环境变量
// → secretfile 展开（docs/design/02 §2）。
type AppConfig struct {
	Listen string `yaml:"listen" default:":8080"`
	Env    string `yaml:"env"    default:"dev"`
	JWT    struct {
		Issuer     string `yaml:"issuer"`
		Audience   string `yaml:"audience"`
		HMACSecret string `yaml:"hmacSecret" secret:"true"`
	} `yaml:"jwt"`
	Jobs struct {
		Concurrency int `yaml:"concurrency" default:"4"`
		QueueSize   int `yaml:"queueSize"   default:"256"`
	} `yaml:"jobs"`
}

func main() {
	cfg, err := config.Load[AppConfig](
		config.WithEnvPrefix("ORDERKIT"),
		config.WithAllowMissingFile(), // 示例允许无配置文件启动
	)
	if err != nil {
		fatal("config: %v", err)
	}
	logger, err := obs.NewLogger(obs.ObsConfig{
		ServiceName: "orderkit", Env: cfg.Env, Level: slog.LevelInfo, Writer: os.Stdout,
	})
	if err != nil {
		fatal("obs: %v", err)
	}
	worker, err := jobs.NewWorker(jobs.WorkerConfig{
		Concurrency: cfg.Jobs.Concurrency,
		QueueSize:   cfg.Jobs.QueueSize,
	})
	if err != nil {
		fatal("jobs: %v", err)
	}
	if err := worker.Register("send-coupon", func(ctx context.Context, j jobs.Job) error {
		logger.InfoContext(ctx, "coupon sent", "payload", j.Payload)
		return nil
	}); err != nil {
		fatal("register job: %v", err)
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
		fatal("ratelimit: %v", err)
	}
	verifier, err := auth.NewJWTVerifier(auth.JWTConfig{
		Algorithms: []string{"HS256"},
		HMACSecret: []byte(cfg.JWT.HMACSecret),
		Issuer:     cfg.JWT.Issuer,
		Audience:   cfg.JWT.Audience,
	})
	if err != nil {
		fatal("auth: %v", err)
	}

	order := &orderService{logger: logger, worker: worker}
	app, err := core.NewApp(
		core.WithAddr(cfg.Listen),
		core.WithLogger(logger),
		core.WithModules(order, worker),
		core.WithMiddleware(limiter),
		core.WithAuthVerifier(verifier),
		core.WithServiceInfo("orderkit", "1.0.0"),
	)
	if err != nil {
		fatal("app: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	logger.Info("orderkit starting", "addr", cfg.Listen, "env", cfg.Env)
	if err := app.Run(ctx); err != nil && err != http.ErrServerClosed {
		fatal("run: %v", err)
	}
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
