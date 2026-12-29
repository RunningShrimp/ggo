// TestExposure 证明业务入口与诊断面隔离：
// 白名单在 buildOrderkit 装配内，docs/openapi.json、metrics、pprof 在业务端口均 404；
// 管理端独立回环端口，健康探针 200，pprof 默认关（404），未配 MetricsHandler 时 metrics 404。
// 入口指标由同一装配记录：ggo_http_requests_total 与 ggo_build_info。
package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/kit/auth"
	"github.com/RunningShrimp/ggo/kit/jobs"
	"github.com/RunningShrimp/ggo/kit/obs"
)

// exposureFixtures 装配与 main 相同的全链路；返回业务白名单入口与管理端基址。
func exposureFixtures(t *testing.T) (business *httptest.Server, adminBase string, metrics *entryMetrics) {
	t.Helper()
	cfg := AppConfig{}
	cfg.Listen = "127.0.0.1:0"
	cfg.AdminAddr = "127.0.0.1:0"
	cfg.Env = "dev"
	cfg.APIKey = "test-api-key-orderkit-32bytes-ok"
	cfg.Jobs.Concurrency = 2
	cfg.Jobs.QueueSize = 64
	_, srv, _, metrics, err := buildOrderkit(&cfg)
	if err != nil {
		t.Fatalf("buildOrderkit: %v", err)
	}
	business = httptest.NewServer(srv)
	t.Cleanup(business.Close)

	// 管理端：独立回环随机端口；不配 MetricsHandler、不显式开 pprof（默认关）。
	adminSrv, err := obs.NewAdminServer(obs.WithAdminAddr("127.0.0.1:0"))
	if err != nil {
		t.Fatalf("NewAdminServer: %v", err)
	}
	addr, err := adminSrv.Bind(context.Background())
	if err != nil {
		t.Fatalf("admin bind: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = adminSrv.Serve(context.Background())
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = adminSrv.Drain(ctx)
		<-done
	})
	adminBase = "http://" + addr.Addr
	waitForAdmin(t, adminBase)
	return business, adminBase, metrics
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

	code, _ := getExposure(t, adminBase+"/healthz")
	if code != http.StatusOK {
		t.Fatalf("admin healthz: got %d want 200", code)
	}

	// pprof 默认关。
	code, _ = getExposure(t, adminBase+"/debug/pprof/")
	if code != http.StatusNotFound {
		t.Fatalf("admin pprof default: got %d want 404", code)
	}

	// 未配 MetricsHandler，metrics 404。
	code, _ = getExposure(t, adminBase+"/metrics")
	if code != http.StatusNotFound {
		t.Fatalf("admin metrics without handler: got %d want 404", code)
	}
}

// TestExposureAdminMetricsAndPprof 证明管理面在显式配置后可用：MetricsHandler 渲染
// 指标、pprof 仅在显式开关下挂载。
func TestExposureAdminMetricsAndPprof(t *testing.T) {
	mh := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ggo_test_total 1\n"))
	})
	srv, err := obs.NewAdminServer(
		obs.WithAdminAddr("127.0.0.1:0"),
		obs.WithMetricsHandler(mh),
		obs.WithPprof(true),
	)
	if err != nil {
		t.Fatalf("NewAdminServer: %v", err)
	}
	addr, err := srv.Bind(context.Background())
	if err != nil {
		t.Fatalf("admin bind: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = srv.Serve(context.Background())
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Drain(ctx)
		<-done
	})
	base := "http://" + addr.Addr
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
// 只带 X-Demo-User/X-Demo-Perms、不带 API Key 的写请求必须 401。
func TestExposureDemoHeaderRejected(t *testing.T) {
	business, _, _ := exposureFixtures(t)
	req, err := http.NewRequest(http.MethodPost, business.URL+"/v1/orders", strings.NewReader(`{"sku":"sku-1","qty":1}`))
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

// TestExposureEntryMetrics 证明生产装配记录入口计数与版本，且健康探针不混入 /v1/orders 指标。
func TestExposureEntryMetrics(t *testing.T) {
	business, _, metrics := exposureFixtures(t)
	if code, _ := getExposure(t, business.URL+"/healthz"); code != http.StatusOK {
		t.Fatalf("GET /healthz: got %d want 200", code)
	}
	if code, _ := getExposure(t, business.URL+"/v1/orders"); code != http.StatusOK {
		t.Fatalf("GET /v1/orders: got %d want 200", code)
	}
	resp, err := http.Post(business.URL+"/v1/orders", "application/json", nil)
	if err != nil {
		t.Fatalf("POST /v1/orders: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()

	out := metrics.render()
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

func TestExposureAdminReadinessGate(t *testing.T) {
	cfg := AppConfig{}
	cfg.Listen = "127.0.0.1:0"
	cfg.AdminAddr = "127.0.0.1:0"
	cfg.Env = "dev"
	cfg.APIKey = "test-api-key-orderkit-32bytes-ok"
	cfg.Jobs.Concurrency = 1
	cfg.Jobs.QueueSize = 8
	_, _, admin, _, err := buildOrderkit(&cfg)
	if err != nil {
		t.Fatalf("buildOrderkit: %v", err)
	}
	addr, err := admin.Bind(context.Background())
	if err != nil {
		t.Fatalf("admin bind: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = admin.Serve(context.Background())
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = admin.Drain(ctx)
		<-done
	})
	base := "http://" + addr.Addr
	waitForAdmin(t, base)
	// Before host.Run marks Ready(), the readiness gate must keep /readyz closed (503).
	if code, body := getExposure(t, base+"/readyz"); code != http.StatusServiceUnavailable {
		t.Fatalf("admin /readyz before host ready: got %d (%s), want 503", code, body)
	}
}

func TestOrderCreateRequiresOrderCreatePerm(t *testing.T) {
	verifier, err := auth.NewAPIKeyVerifier(
		auth.WithKey(auth.APIKeyEntry{Key: "orderkit-no-perm-key-01", Subject: "reader", Perms: []string{"order:read"}}),
		auth.WithKey(auth.APIKeyEntry{Key: "orderkit-writer-key-001", Subject: "writer", Perms: []string{"order:create"}}),
	)
	if err != nil {
		t.Fatalf("verifier: %v", err)
	}
	pool, err := jobs.NewPool(jobs.WithName("perm-test-jobs"), jobs.WithConcurrency(1), jobs.WithQueueSize(8))
	if err != nil {
		t.Fatalf("jobs.NewPool: %v", err)
	}
	if err := pool.Register("send-coupon", func(context.Context, jobs.Job) error { return nil }); err != nil {
		t.Fatalf("register job: %v", err)
	}
	if _, err := pool.Bind(context.Background()); err != nil {
		t.Fatalf("pool bind: %v", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = pool.Serve(context.Background())
	}()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = pool.Drain(ctx)
		<-done
	})

	srv, err := httpx.New(httpx.WithAuthVerifier(verifier))
	if err != nil {
		t.Fatalf("httpx.New: %v", err)
	}
	(&orderService{logger: defaultTestLogger(), pool: pool}).Routes(srv)
	if err := srv.Build(); err != nil {
		t.Fatalf("srv.Build: %v", err)
	}
	ts := httptest.NewServer(srv)
	defer ts.Close()

	postOrder := func(key string) int {
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/v1/orders", strings.NewReader(`{"sku":"sku-1","qty":1}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if code := postOrder("orderkit-no-perm-key-01"); code != http.StatusForbidden {
		t.Fatalf("POST /v1/orders without order:create perm: got %d, want 403", code)
	}
	if code := postOrder("orderkit-writer-key-001"); code != http.StatusOK {
		t.Fatalf("POST /v1/orders with order:create perm: got %d, want 200", code)
	}
}

func defaultTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}
