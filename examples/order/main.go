// examples/order 主程序（docs/roadmap.md Phase 1 垂直切片）。
// go run ./examples/order 启动一个完整 gGo 服务；
// 演示鉴权用 demoVerifier：X-Demo-User、X-Demo-Tenant、X-Demo-Perms 直接映射 Principal。
package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
)

// demoVerifier 从演示头构造 Principal；缺 X-Demo-User 视为未认证。
type demoVerifier struct{}

func (demoVerifier) Verify(_ context.Context, r *http.Request) (contract.Principal, error) {
	subject := r.Header.Get("X-Demo-User")
	if subject == "" {
		return contract.Principal{}, contract.NewError(contract.KindUnauthenticated, "",
			"missing X-Demo-User header")
	}
	p := contract.Principal{Subject: subject, Tenant: r.Header.Get("X-Demo-Tenant")}
	if perms := r.Header.Get("X-Demo-Perms"); perms != "" {
		p.Perms = splitCSV(perms)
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

// buildServer 装配 httpx.Server：模块、鉴权、观测日志。
func buildServer() (*httpx.Server, *slog.Logger, error) {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	srv, err := httpx.New(
		httpx.WithName("order-example"),
		httpx.WithAddr("127.0.0.1:8080"),
		httpx.WithLogger(logger),
		httpx.WithAuthVerifier(demoVerifier{}),
	)
	if err != nil {
		return nil, nil, err
	}
	NewOrderModule(NewOrderService(NewOrderRepo())).Routes(srv)
	if err := srv.Build(); err != nil {
		return nil, nil, err
	}
	return srv, logger, nil
}

func main() {
	srv, logger, err := buildServer()
	if err != nil {
		slog.Error("build server failed", "err", err)
		os.Exit(1)
	}
	h, err := host.New(host.WithLogger(logger), host.WithTransports(srv))
	if err != nil {
		slog.Error("build host failed", "err", err)
		os.Exit(1)
	}
	if err := h.Run(context.Background()); err != nil {
		slog.Error("server exited with error", "err", err)
		os.Exit(1)
	}
}
