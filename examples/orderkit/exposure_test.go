// TestExposure 证明业务入口与诊断面隔离（docs/roadmap-2027.md 第四节 Spring 行）：
// 白名单在 buildOrderkit 装配内，docs/openapi.json、metrics、pprof 在业务端口均 404；
// 管理端独立回环端口，健康探针 200，pprof 默认关（404），未配 Registry 时 metrics 404。
// 入口指标（B5）由同一装配记录：ggo_http_requests_total 与 ggo_build_info。
package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/kit/obs"
)

// exposureFixtures 装配与 main 相同的全链路；返回业务白名单入口与管理端基址。
func exposureFixtures(t *testing.T) (business *httptest.Server, adminBase string, registry *obs.Registry) {
	t.Helper()
	cfg := AppConfig{}
	cfg.Listen = "127.0.0.1:0" // 不真监听；测试入口由 httptest 承担
	cfg.Env = "dev"
	cfg.JWT.Issuer = "orderkit-test"
	cfg.JWT.Audience = "orderkit-test"
	cfg.JWT.HMACSecret = "test-secret-at-least-32-bytes-ok"
	cfg.Jobs.Concurrency = 2
	cfg.Jobs.QueueSize = 64
	app, logger, registry, err := buildOrderkit(&cfg)
	if err != nil {
		t.Fatalf("buildOrderkit: %v", err)
	}
	if app == nil || logger == nil || registry == nil {
		t.Fatal("buildOrderkit returned nil app, logger or registry")
	}

	business = httptest.NewServer(app.Handler())
	t.Cleanup(business.Close)

	// 管理端：独立回环随机端口；不配 Registry、不显式开 pprof（默认关）。
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen admin: %v", err)
	}
	if tcp, ok := l.Addr().(*net.TCPAddr); !ok || !tcp.IP.IsLoopback() {
		t.Fatalf("admin addr must be loopback, got %v", l.Addr())
	}
	adminSrv, err := obs.NewAdminServer(obs.WithAddr("127.0.0.1:0"), obs.WithLogger(logger))
	if err != nil {
		t.Fatalf("NewAdminServer: %v", err)
	}
	go func() { _ = adminSrv.Serve(l) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = adminSrv.Shutdown(ctx)
	})
	adminBase = "http://" + l.Addr().String()
	waitForAdmin(t, adminBase)
	return business, adminBase, registry
}

func waitForAdmin(t *testing.T, base string) {
	t.Helper()
	for i := 0; i < 100; i++ {
		resp, err := http.Get(base + "/healthz")
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("admin server never reachable at %s", base)
}

func getExposure(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatalf("GET %s: %v", url, err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read %s: %v", url, err)
	}
	return resp.StatusCode, string(body)
}

func TestExposure(t *testing.T) {
	business, _, _ := exposureFixtures(t)

	// 业务入口不得读取诊断面：四条路径全 404。
	for _, p := range []string{"/docs", "/docs/openapi.json", "/metrics", "/debug/pprof/"} {
		code, _ := getExposure(t, business.URL+p)
		if code != http.StatusNotFound {
			t.Fatalf("business entry exposes %s: got %d want 404", p, code)
		}
	}

	// 白名单路径不被外层拦截（readyz 无 checker 时内核语义 503，非 404）。
	for _, p := range []string{"/healthz", "/readyz", "/v1/orders"} {
		code, _ := getExposure(t, business.URL+p)
		if code == http.StatusNotFound {
			t.Fatalf("whitelist path %s blocked by exposure whitelist", p)
		}
	}

	// 正信号：健康探针与业务公开读均 200。
	for _, p := range []string{"/healthz", "/v1/orders"} {
		code, _ := getExposure(t, business.URL+p)
		if code != http.StatusOK {
			t.Fatalf("whitelist path %s not OK: got %d want 200", p, code)
		}
	}

	// 业务写端点仍受鉴权保护：匿名创建 401（鉴权语义不变）。
	resp, err := http.Post(business.URL+"/v1/orders", "application/json", nil)
	if err != nil {
		t.Fatalf("POST orders: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("anonymous POST /v1/orders: got %d want 401", resp.StatusCode)
	}
}

func TestExposureAdminSide(t *testing.T) {
	_, adminBase, _ := exposureFixtures(t)

	code, body := getExposure(t, adminBase+"/healthz")
	if code != http.StatusOK || body != "ok" {
		t.Fatalf("admin healthz: got %d %q want 200 ok", code, body)
	}

	// pprof 默认关。
	code, _ = getExposure(t, adminBase+"/debug/pprof/")
	if code != http.StatusNotFound {
		t.Fatalf("admin pprof default: got %d want 404", code)
	}

	// 未配 Registry，metrics 404。
	code, _ = getExposure(t, adminBase+"/metrics")
	if code != http.StatusNotFound {
		t.Fatalf("admin metrics without registry: got %d want 404", code)
	}
}

// TestExposureAdminMetricsAndPprof 证明管理面在显式配置后可用：Registry 渲染
// 指标、pprof 仅在显式开关下挂载。
func TestExposureAdminMetricsAndPprof(t *testing.T) {
	reg := obs.NewRegistry()
	reg.Counter("ggo_test_total", "test counter").Inc()

	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen admin: %v", err)
	}
	srv, err := obs.NewAdminServer(
		obs.WithAddr("127.0.0.1:0"),
		obs.WithRegistry(reg),
		obs.WithPprofEnabled(true),
	)
	if err != nil {
		t.Fatalf("NewAdminServer: %v", err)
	}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	})
	base := "http://" + l.Addr().String()
	waitForAdmin(t, base)

	code, body := getExposure(t, base+"/metrics")
	if code != http.StatusOK || !strings.Contains(body, "ggo_test_total") {
		t.Fatalf("admin metrics: got %d body=%q", code, body)
	}
	if code, _ := getExposure(t, base+"/debug/pprof/"); code != http.StatusOK {
		t.Fatalf("admin pprof enabled: got %d want 200", code)
	}
}

// TestExposureDemoHeaderRejected 证明示例的演示头认证没有进入生产装配：
// 只带 X-Demo-User/X-Demo-Perms、不带 JWT 的写请求必须 401。
func TestExposureDemoHeaderRejected(t *testing.T) {
	business, _, _ := exposureFixtures(t)
	req, err := http.NewRequest(http.MethodPost, business.URL+"/v1/orders", strings.NewReader(`{"sku":"sku-1","quantity":1}`))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Demo-User", "alice")
	req.Header.Set("X-Demo-Perms", "order:create")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST orders: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("demo header accepted: got %d want 401", resp.StatusCode)
	}
}

// TestExposureEntryMetrics 证明生产装配记录入口计数与版本：B5 的告警信号来自这里。
func TestExposureEntryMetrics(t *testing.T) {
	business, _, registry := exposureFixtures(t)
	if code, _ := getExposure(t, business.URL+"/v1/orders"); code != http.StatusOK {
		t.Fatalf("GET /v1/orders: got %d want 200", code)
	}
	resp, err := http.Post(business.URL+"/v1/orders", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /v1/orders: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	out := registry.RenderMetrics()
	for _, want := range []string{
		`ggo_http_requests_total{method="GET",route="/v1/orders",status_class="2xx"} 1`,
		`ggo_http_requests_total{method="POST",route="/v1/orders",status_class="4xx"} 1`,
		`ggo_build_info{service="orderkit",version="1.0.0"} 1`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("metrics missing %q: %s", want, out)
		}
	}
	// 白名单挡住的路由不进入指标：标签只允许低基数模板。
	if strings.Contains(out, `route="UNMATCHED"`) {
		t.Fatalf("unexpected UNMATCHED route in metrics: %s", out)
	}
}
