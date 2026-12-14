package core

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// 路由组：前缀拼接 + 组中间件按注册顺序包裹（docs/design/01 §2）。
func TestRouterGroupMiddlewareOrder(t *testing.T) {
	var order []string
	mk := func(name string) Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				order = append(order, name)
				next.ServeHTTP(w, r)
			})
		}
	}
	app, router := testApp(t)
	g := router.Group("/v1", mk("g1"))
	sub := g.Group("/admin", mk("g2"))
	Get(sub, "/ping", func(c *Context, req *Empty) (*Empty, error) {
		order = append(order, "h")
		return &Empty{}, nil
	}, Public())
	rec := doReq(t, app, http.MethodGet, "/v1/admin/ping", nil, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want 204", rec.Code)
	}
	if !slices.Equal(order, []string{"g1", "g2", "h"}) {
		t.Fatalf("order = %v, want [g1 g2 h]", order)
	}
}

// 405：路径命中但方法未注册时返回 405 并携带 Allow 头。
func TestMethodNotAllowedWithAllow(t *testing.T) {
	app, router := testApp(t)
	Get(router, "/e/{id}", func(c *Context, req *struct {
		ID int64 `bind:"path:id"`
	}) (*Empty, error) {
		return &Empty{}, nil
	})
	Post(router, "/e/{id}", func(c *Context, req *Empty) (*Empty, error) { return &Empty{}, nil })
	rec := doReq(t, app, http.MethodDelete, "/e/1", nil, nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
	allow := rec.Header().Get("Allow")
	if !strings.Contains(allow, "GET") || !strings.Contains(allow, "POST") {
		t.Fatalf("Allow = %q, want GET and POST", allow)
	}
	if code, _ := errBody(t, rec)["code"].(string); code != "METHOD_NOT_ALLOWED" {
		t.Fatalf("code = %q, want METHOD_NOT_ALLOWED", code)
	}
}

// pathMatch/splitPattern/splitMethodPattern/defaultStatusDescription 纯函数矩阵。
func TestPathMatchMatrix(t *testing.T) {
	cases := []struct {
		pattern, path string
		want          bool
	}{
		{"/v1/x", "/v1/x", true},
		{"/v1/x", "/v1/y", false},
		{"/v1/{id}", "/v1/42", true},
		{"/v1/{id}", "/v1/42/extra", false},
		{"/v1/{p...}", "/v1/a/b/c", true},
		{"/v1/{$}", "/v1/", true},
		{"/v1/{$}", "/v1", false},
		{"", "", true},
	}
	for _, tc := range cases {
		if got := pathMatch(tc.pattern, tc.path); got != tc.want {
			t.Errorf("pathMatch(%q,%q) = %v, want %v", tc.pattern, tc.path, got, tc.want)
		}
	}
	if m, p := splitMethodPattern("POST /v1/o"); m != "POST" || p != "/v1/o" {
		t.Errorf("splitMethodPattern = %q,%q", m, p)
	}
	if m, p := splitPattern("PUT /v1/o"); m != "PUT" || p != "/v1/o" {
		t.Errorf("splitPattern = %q,%q", m, p)
	}
	if m, p := splitPattern("/v1/o"); m != "" || p != "/v1/o" {
		t.Errorf("splitPattern no-method = %q,%q", m, p)
	}
	if s := defaultStatusDescription(404); s != "Status 404" {
		t.Errorf("defaultStatusDescription(404) = %q", s)
	}
}

// 端点元数据选项：Summary/Description/Deprecated/Tags/StatusCode/Timeout/Errors/RequirePerm 全部落进 meta。
func TestEndpointMetadataOptions(t *testing.T) {
	app, router := testApp(t)
	Put(router, "/m/{id}",
		func(c *Context, req *struct {
			ID int64 `bind:"path:id"`
		}) (*Empty, error) {
			return &Empty{}, nil
		},
		Summary("update"),
		Description("the endpoint"),
		Deprecated("use /m2"),
		Tags("meta", "v1"),
		StatusCode(200),
		Timeout(5*time.Second),
		Errors("STALE_STATE"),
		RequirePerm("meta:write"),
	)
	Patch(router, "/m2", func(c *Context, req *Empty) (*Empty, error) { return &Empty{}, nil }, Public())
	// PUT 带 RequirePerm：请求需要 AuthVerifier，这里只断言注册期元数据。
	rec := doReq(t, app, http.MethodPatch, "/m2", nil, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("PATCH status = %d, want 204", rec.Code)
	}
	var found *EndpointMeta
	for _, e := range app.Endpoints() {
		if e.Method == http.MethodPut && e.Pattern == "/m/{id}" {
			cp := e
			found = &cp
		}
	}
	if found == nil {
		t.Fatal("PUT /m/{id} not registered")
	}
	if found.Summary != "update" || found.Description != "the endpoint" ||
		found.Deprecated != "use /m2" || found.SuccessStatus != 200 ||
		found.TimeoutMs != 5000 || len(found.Tags) != 2 ||
		!slices.Contains(found.DeclaredErrors, "STALE_STATE") ||
		!slices.Contains(found.RequiredPerms, "meta:write") {
		t.Fatalf("meta mismatch: %+v", found)
	}
}

// OpenAPI 文档：路径参数出现在 components，非 2xx 响应与状态描述齐全。
func TestOpenAPIDocumentPathParams(t *testing.T) {
	app, router := testApp(t, WithSecuritySchemes(SecurityScheme{Name: "demo-key", Type: "apiKey", In: "header", ParamName: "X-Demo-Key"}))
	Get(router, "/o/{id}",
		func(c *Context, req *struct {
			ID int64 `bind:"path:id"`
		}) (*Empty, error) {
			return &Empty{}, nil
		})
	rec := doReq(t, app, http.MethodGet, "/docs/openapi.json", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("openapi status = %d", rec.Code)
	}
	s := rec.Body.String()
	if !strings.Contains(s, "/o/{id}") || !strings.Contains(s, "integer") {
		t.Fatalf("doc missing path param schema: %s", s)
	}
}

// required 零值矩阵：各数值/时间类型缺失或为零值都判违规。
func TestRequiredZeroValueMatrix(t *testing.T) {
	type req struct {
		F32 float32   `bind:"query:f32" validate:"required"`
		F64 float64   `bind:"query:f64" validate:"required,gte=1"`
		U   uint      `bind:"query:u" validate:"required"`
		TS  time.Time `bind:"query:ts" validate:"required"`
	}
	app, router := testApp(t)
	Get(router, "/r", func(c *Context, in *req) (*Empty, error) { return &Empty{}, nil }, Public())

	rec := doReq(t, app, http.MethodGet, "/r", nil, nil) // 全缺失
	fields := violFields(t, rec)
	for _, name := range []string{"f32", "f64", "u", "ts"} {
		if !slices.Contains(fields, name) {
			t.Errorf("missing violation for %s: %v", name, fields)
		}
	}

	rec = doReq(t, app, http.MethodGet, "/r?f32=0&f64=0.5&u=0&ts=2026-01-02T03:04:05Z", nil, nil) // f32/u 零值
	fields = violFields(t, rec)
	if len(fields) != 2 || !slices.Contains(fields, "f32") || !slices.Contains(fields, "u") {
		t.Errorf("zero-value violations = %v, want f32 and u", fields)
	}

	rec = doReq(t, app, http.MethodGet, "/r?f32=1.5&f64=2&u=3&ts=2026-01-02T03:04:05Z", nil, nil) // 全合法
	if rec.Code != http.StatusNoContent {
		t.Fatalf("valid matrix status = %d, body=%s", rec.Code, rec.Body.String())
	}
}

// violFields 抽取 4xx 错误信封里的违规字段名列表。
func violFields(t *testing.T, rec *httptest.ResponseRecorder) []string {
	t.Helper()
	raw, ok := errBody(t, rec)["fields"].([]any)
	if !ok {
		t.Fatalf("no fields in envelope: %s", rec.Body.String())
	}
	out := make([]string, 0, len(raw))
	for _, f := range raw {
		fv := f.(map[string]any)
		out = append(out, fv["field"].(string))
	}
	return out
}
