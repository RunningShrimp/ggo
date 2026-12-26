package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"time"

	"github.com/RunningShrimp/ggo/core"
)

// moduleFunc 是函数式 core.Module 适配器。
type moduleFunc struct {
	name   string
	routes func(*core.Router)
}

func (m moduleFunc) Name() string          { return m.name }
func (m moduleFunc) Routes(r *core.Router) { m.routes(r) }

// dbHealthModule 把 data.DBBundle 的健康探针与关闭钩子挂为模块（readyz 自动发现 HealthChecker，停机逆序 OnStop）。
type dbHealthModule struct {
	name string
	hc   core.HealthChecker
	stop core.Stopper
}

func (m dbHealthModule) Name() string                     { return m.name }
func (m dbHealthModule) Routes(_ *core.Router)            {}
func (m dbHealthModule) Health(ctx context.Context) error { return m.hc.Health(ctx) }
func (m dbHealthModule) OnStop(ctx context.Context) error {
	if m.stop == nil {
		return nil
	}
	return m.stop.OnStop(ctx)
}

func main() {
	var (
		addr   = flag.String("addr", ":8080", "监听地址")
		dsn    = flag.String("db", "ruoyi.db", "SQLite 数据库文件")
		secret = flag.String("jwt-secret", os.Getenv("RUOYI_JWT_SECRET"), "HS256 签名密钥（>=16 字节；必填，或 --demo 使用内置演示密钥）")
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
	queue, err := newOperLogQueue(bundle.DB)
	if err != nil {
		slog.Error("ruoyi: init operlog queue", "err", err)
		os.Exit(1)
	}
	loginLogQ, err := newLoginLogQueue(bundle.DB)
	if err != nil {
		slog.Error("ruoyi: init loginlog queue", "err", err)
		os.Exit(1)
	}
	store, err := NewStore(WithDB(bundle.DB), WithLogs(queue))
	if err != nil {
		slog.Error("ruoyi: init store", "err", err)
		os.Exit(1)
	}
	authSvc, err := NewAuthService(
		WithAuthDB(bundle.DB),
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

	app, err := core.NewApp(
		core.WithAddr(*addr),
		core.WithServiceInfo("gGo-RuoYi", "1.0.0"),
		core.WithResponseEnvelope(false),
		core.WithAuthVerifier(verifier),
		core.WithSecuritySchemes(core.SecurityScheme{Name: "ruoyi-jwt", Type: "http", Scheme: "bearer", BearerFormat: "JWT", Description: "登录 /login 获取 token 后调用：请求头 Authorization: Bearer <token>"}),
		core.WithStrictAuth(true),
		core.WithErrorMapper(errorMapper),
		core.WithModules(
			store.module(authSvc),
			dbHealthModule{name: "sqlite", hc: bundle.Health, stop: bundle.Stop},
			queue.worker,
			loginLogQ.worker,
		),
		core.WithMiddleware(operLogMiddleware(queue)),
	)
	if err != nil {
		slog.Error("ruoyi: build app", "err", err)
		os.Exit(1)
	}
	slog.Info("ruoyi: listening", "addr", *addr)
	if err := app.Run(context.Background()); err != nil {
		slog.Error("ruoyi: run", "err", err)
		os.Exit(1)
	}
}
