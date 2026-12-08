package core

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

// 基准门禁：docs/core-api-spec.md §4 性能预算。
// 行 1/2 测端点流水线（Context 池 → dispatch → bind/validate → 编码）；
// 行 3 测完整 Handler() 全局中间件链（Recover + RequestID + MaxBody + AccessLog + Auth Gate）。

type benchEmpty struct{}

type benchPing struct {
	Msg string `json:"msg"`
}

type benchOrderReq struct {
	ID    int64  `bind:"path:id" validate:"required,gt=0"`
	Page  int    `bind:"query:page" validate:"gte=0"`
	Trace string `bind:"header:X-Trace-Id"`
	Note  string `json:"note" validate:"required,max=64"`
}

type benchOrderResp struct {
	ID   int64  `json:"id"`
	Note string `json:"note"`
}

// benchVerifier 固定放行并携带 perms，模拟已登录主体。
type benchVerifier struct{}

func (benchVerifier) Verify(_ context.Context, _ *http.Request) (Principal, error) {
	return Principal{
		Subject: "bench-user",
		Perms:   map[string]struct{}{"orders:write": {}},
	}, nil
}

type benchStaticModule struct{}

func (benchStaticModule) Name() string { return "bench" }

func (benchStaticModule) Routes(r *Router) {
	Get[benchEmpty, benchPing](r, "/ping", func(_ *Context, _ *benchEmpty) (*benchPing, error) {
		return &benchPing{Msg: "pong"}, nil
	}, Public())
	Get[benchOrderReq, benchOrderResp](r, "/orders/{id}",
		func(_ *Context, req *benchOrderReq) (*benchOrderResp, error) {
			return &benchOrderResp{ID: req.ID, Note: req.Note}, nil
		}, Public())
	Post[benchOrderReq, benchOrderResp](r, "/orders/{id}/items",
		func(_ *Context, req *benchOrderReq) (*benchOrderResp, error) {
			return &benchOrderResp{ID: req.ID, Note: req.Note}, nil
		}, Public())
	Post[benchOrderReq, benchOrderResp](r, "/orders/{id}/review",
		func(_ *Context, req *benchOrderReq) (*benchOrderResp, error) {
			return &benchOrderResp{ID: req.ID, Note: req.Note}, nil
		}, RequireAuth())
}

func benchApp(b *testing.B, extra ...Option) *App {
	b.Helper()
	opts := append([]Option{
		WithLogger(slog.New(slog.NewJSONHandler(io.Discard, nil))),
		WithModules(benchStaticModule{}),
		WithAuthVerifier(benchVerifier{}),
	}, extra...)
	app, err := NewApp(opts...)
	if err != nil {
		b.Fatal(err)
	}
	return app
}

// endpointServe 取某端点最终处理器（不含全局中间件），测纯框架流水线。
func endpointServe(b *testing.B, app *App, tmpl, method string) http.Handler {
	b.Helper()
	m := app.routes[tmpl]
	if m == nil || m[method] == nil {
		b.Fatalf("endpoint %s %s not registered", method, tmpl)
	}
	return m[method].serve
}

func benchServeNoBody(b *testing.B, h http.Handler, target string) {
	b.Helper()
	req := httptest.NewRequest(http.MethodGet, target, nil)
	rec := httptest.NewRecorder()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rec.Body.Reset()
		rec.Code = http.StatusOK
		rec.Flushed = false
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
	}
}

// resetReader 复用的请求体读取器：每轮 Reset 而非重建，基准 harness 零分配。
type resetReader struct {
	bytes.Reader
}

func (r *resetReader) Close() error { return nil }

func benchServeBody(b *testing.B, h http.Handler, target, body string) {
	b.Helper()
	var rr resetReader
	payload := []byte(body)
	req := httptest.NewRequest(http.MethodPost, target, nil)
	// e.serve 绕过了 mux，PathValue 需手动注入（与 mux 匹配后的效果一致）。
	req.SetPathValue("id", "42")
	rec := httptest.NewRecorder()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		rec.Body.Reset()
		rec.Code = http.StatusOK
		rec.Flushed = false
		rr.Reset(payload)
		req.Body = &rr
		req.ContentLength = int64(len(payload))
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			b.Fatalf("status %d: %s", rec.Code, rec.Body.String())
		}
	}
}

// BenchmarkStaticRoute 预算：<800 ns/op、<=3 allocs/op。
func BenchmarkStaticRoute(b *testing.B) {
	app := benchApp(b)
	benchServeNoBody(b, endpointServe(b, app, "/ping", http.MethodGet), "/ping")
}

// BenchmarkBindRoute 预算：<2.5µs/op、<=8 allocs/op（path+query+header+JSON+validate）。
func BenchmarkBindRoute(b *testing.B) {
	app := benchApp(b)
	benchServeBody(b, endpointServe(b, app, "/orders/{id}/items", http.MethodPost),
		"/orders/42/items?page=2", `{"note":"hello"}`)
}

// BenchmarkMiddlewareChain 预算：<5µs/op、<=15 allocs/op。
// 链：Recover + RequestID + MaxBody + AccessLog + Auth Gate。
func BenchmarkMiddlewareChain(b *testing.B) {
	app := benchApp(b)
	benchServeBody(b, app.Handler(), "/orders/7/review?page=1", `{"note":"bench"}`)
}
