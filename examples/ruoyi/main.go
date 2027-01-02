package main

import (
	"context"
	"encoding/json"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
)

// dbHealthModule 把 kit/data.DB 的健康探针与关闭钩子挂为 host.Component。
type dbHealthModule struct {
	name string
	hc   host.HealthChecker
	stop host.Stopper
}

func (m dbHealthModule) Name() string                     { return m.name }
func (m dbHealthModule) Health(ctx context.Context) error { return m.hc.Health(ctx) }
func (m dbHealthModule) OnStop(ctx context.Context) error {
	if m.stop == nil {
		return nil
	}
	return m.stop.OnStop(ctx)
}

func registerReadyz(s *httpx.Server, hr *host.HealthRunner) {
	s.Raw(http.MethodGet, "/readyz", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rep := hr.Check(r.Context())
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		ready := rep.Status == "ok"
		status := "ok"
		if !ready {
			status = "degraded"
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(struct {
			Status string `json:"status"`
			Ready  bool   `json:"ready"`
		}{Status: status, Ready: ready})
	}), httpx.Public())
}

func main() {
	var (
		addr   = flag.String("addr", ":8080", "监听地址")
		dsn    = flag.String("db", "ruoyi.db", "SQLite 数据库文件")
		secret = flag.String("jwt-secret", os.Getenv("RUOYI_JWT_SECRET"), "HS256 签名密钥（>=32 字节；必填，或 --demo 使用内置演示密钥）")
		demo   = flag.Bool("demo", false, "演示模式：未提供密钥时使用内置演示密钥（仅供本地演示，禁止用于生产）")
	)
	flag.Parse()
	resolved, err := resolveJWTSecret(*secret, *demo)
	if err != nil {
		slog.Error(err.Error())
		os.Exit(1)
	}
	*secret = resolved

	bundle, err := openDB(*dsn)
	if err != nil {
		slog.Error("ruoyi: init db", "err", err)
		os.Exit(1)
	}
	queue, err := newOperLogQueue(bundle.SQL())
	if err != nil {
		slog.Error("ruoyi: init operlog queue", "err", err)
		os.Exit(1)
	}
	loginLogQ, err := newLoginLogQueue(bundle.SQL())
	if err != nil {
		slog.Error("ruoyi: init loginlog queue", "err", err)
		os.Exit(1)
	}
	store, err := NewStore(WithDB(bundle.SQL()), WithLogs(queue))
	if err != nil {
		slog.Error("ruoyi: init store", "err", err)
		os.Exit(1)
	}
	authSvc, err := NewAuthService(
		WithAuthDB(bundle.SQL()),
		WithSecret([]byte(*secret)),
		WithIssuer("ruoyi-ggo"),
		WithAudience("ruoyi-web"),
		WithTTL(30*time.Minute),
		WithLoginLog(loginLogQ),
	)
	if err != nil {
		slog.Error("ruoyi: init auth", "err", err)
		os.Exit(1)
	}
	verifier, err := authSvc.newJWTVerifier()
	if err != nil {
		slog.Error("ruoyi: init jwt verifier", "err", err)
		os.Exit(1)
	}
	dbComp := dbHealthModule{name: "sqlite", hc: bundle, stop: bundle}
	hr, err := host.NewHealthRunner(host.WithHealthComponents(dbComp))
	if err != nil {
		slog.Error("ruoyi: init health runner", "err", err)
		os.Exit(1)
	}
	srv, err := httpx.New(
		httpx.WithName("gGo-RuoYi"),
		httpx.WithAddr(*addr),
		httpx.WithAuthVerifier(verifier),
		httpx.WithErrorMapper(errorMapper),
		httpx.WithMiddleware(requestMetaMiddleware, operLogMiddleware(queue)),
		httpx.WithPostAuthMiddleware(operLogPrincipalMiddleware),
	)
	if err != nil {
		slog.Error("ruoyi: build server", "err", err)
		os.Exit(1)
	}
	store.registerRoutes(srv, authSvc)
	registerReadyz(srv, hr)
	if err := srv.Build(); err != nil {
		slog.Error("ruoyi: build routes", "err", err)
		os.Exit(1)
	}
	h, err := host.New(
		host.WithHealthRunner(hr),
		host.WithComponents(dbComp),
		host.WithTransports(srv, queue.pool, loginLogQ.pool),
	)
	if err != nil {
		slog.Error("ruoyi: build host", "err", err)
		os.Exit(1)
	}
	slog.Info("ruoyi: listening", "addr", *addr)
	if err := h.Run(context.Background()); err != nil {
		slog.Error("ruoyi: run", "err", err)
		os.Exit(1)
	}
}
