// examples/order 主程序（docs/roadmap.md Phase 1 垂直切片）。
// go run ./examples/order 启动一个完整 gGo 服务；
// 演示鉴权用 demoVerifier：X-Demo-User / X-Demo-Perms 头直接映射 Principal。
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"

	"github.com/RunningShrimp/ggo/core"
)

// demoVerifier 从演示头构造 Principal；缺 X-Demo-User 视为未认证。
type demoVerifier struct{}

func (demoVerifier) Verify(_ context.Context, r *http.Request) (core.Principal, error) {
	subject := r.Header.Get("X-Demo-User")
	if subject == "" {
		return core.Principal{}, core.NewError(core.KindUnauthenticated, "",
			"missing X-Demo-User header")
	}
	p := core.Principal{Subject: subject, Tenant: r.Header.Get("X-Demo-Tenant")}
	if perms := r.Header.Get("X-Demo-Perms"); perms != "" {
		p.Perms = make(map[string]struct{})
		for cur := range splitCSV(perms) {
			p.Perms[cur] = struct{}{}
		}
	}
	return p, nil
}

func splitCSV(s string) map[string]struct{} {
	out := make(map[string]struct{})
	start := 0
	for i := 0; i <= len(s); i++ {
		if i == len(s) || s[i] == ',' {
			if v := s[start:i]; v != "" {
				out[v] = struct{}{}
			}
			start = i + 1
		}
	}
	return out
}

// buildApp 装配完整 App：模块、鉴权、观测日志。
func buildApp() (*core.App, error) {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	repo := NewOrderRepo()
	return core.NewApp(
		core.WithAddr("127.0.0.1:8080"),
		core.WithServiceInfo("order-example", "0.1.0"),
		core.WithLogger(logger),
		core.WithAuthVerifier(demoVerifier{}),
		core.WithSecuritySchemes(core.SecurityScheme{Name: "demo-user", Type: "apiKey", In: "header", ParamName: "X-Demo-User", Description: "演示鉴权：请求头 X-Demo-User 携带主体，X-Demo-Perms 携带逗号分隔权限列表"}),
		core.WithModules(NewOrderModule(NewOrderService(repo))),
	)
}

func main() {
	app, err := buildApp()
	if err != nil {
		slog.Error("build app failed", "err", err)
		os.Exit(1)
	}
	if err := app.Run(context.Background()); err != nil {
		slog.Error("server exited with error", "err", err)
		os.Exit(1)
	}
}
