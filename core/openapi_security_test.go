// OpenAPI 安全映射测试（docs/roadmap-2027.md 决策 2-B）：
// 文档只描述装配方显式声明的凭证来源；无方案、歧义或坏定义时拒绝生成。
package core

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func securitySchemeKey(name string) SecurityScheme {
	return SecurityScheme{Name: name, Type: "apiKey", In: "header", ParamName: "X-" + name}
}

func fetchOpenAPI(t *testing.T, a *App) *httptest.ResponseRecorder {
	t.Helper()
	return doReq(t, a, http.MethodGet, "/docs/openapi.json", nil, nil)
}

func jsonNorm(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return out
}

func TestOpenAPISecurityMapping(t *testing.T) {
	app, r := testApp(t, WithSecuritySchemes(securitySchemeKey("demo-key")))
	Get(r, "/anon", func(c *Context, req *Empty) (*Empty, error) { return nil, nil }, Public())
	Get(r, "/auth", func(c *Context, req *Empty) (*Empty, error) { return nil, nil }, RequireAuth())
	Get(r, "/perm", func(c *Context, req *Empty) (*Empty, error) { return nil, nil }, RequirePerm("orders:pay"))
	rec := fetchOpenAPI(t, app)
	if rec.Code != http.StatusOK {
		t.Fatalf("openapi status = %d body = %s", rec.Code, rec.Body.String())
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("openapi not json: %v", err)
	}
	paths := doc["paths"].(map[string]any)
	anon := paths["/anon"].(map[string]any)["get"].(map[string]any)
	if len(anon["security"].([]any)) != 0 {
		t.Fatalf("anon security = %v, want empty", anon["security"])
	}
	auth := paths["/auth"].(map[string]any)["get"].(map[string]any)
	wantAuth := jsonNorm(t, []any{map[string]any{"demo-key": []any{}}})
	if !reflect.DeepEqual(auth["security"], wantAuth) {
		t.Fatalf("auth security = %v, want %v", auth["security"], wantAuth)
	}
	perm := paths["/perm"].(map[string]any)["get"].(map[string]any)
	wantPerm := jsonNorm(t, []any{map[string]any{"demo-key": []any{"orders:pay"}}})
	if !reflect.DeepEqual(perm["security"], wantPerm) {
		t.Fatalf("perm security = %v, want %v", perm["security"], wantPerm)
	}
	comps := doc["components"].(map[string]any)["securitySchemes"].(map[string]any)["demo-key"].(map[string]any)
	if comps["type"] != "apiKey" || comps["in"] != "header" || comps["name"] != "X-demo-key" {
		t.Fatalf("scheme entry = %v", comps)
	}
}

func TestOpenAPIMissingSchemeRefused(t *testing.T) {
	app, r := testApp(t)
	Get(r, "/auth", func(c *Context, req *Empty) (*Empty, error) { return nil, nil }, RequireAuth())
	rec := fetchOpenAPI(t, app)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("openapi status = %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "DOCS_GENERATION_REFUSED") {
		t.Fatalf("body missing refusal code: %s", rec.Body.String())
	}
}

func TestOpenAPIAmbiguousSchemeRefused(t *testing.T) {
	app, r := testApp(t, WithSecuritySchemes(securitySchemeKey("a"), securitySchemeKey("b")))
	Get(r, "/auth", func(c *Context, req *Empty) (*Empty, error) { return nil, nil }, RequireAuth())
	rec := fetchOpenAPI(t, app)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("openapi status = %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "DOCS_GENERATION_REFUSED") {
		t.Fatalf("body missing refusal code: %s", rec.Body.String())
	}
}

func TestOpenAPIPublicNeedsNoScheme(t *testing.T) {
	app, r := testApp(t)
	Get(r, "/anon", func(c *Context, req *Empty) (*Empty, error) { return nil, nil }, Public())
	rec := fetchOpenAPI(t, app)
	if rec.Code != http.StatusOK {
		t.Fatalf("openapi status = %d, want 200", rec.Code)
	}
}

func TestSecuritySchemeOptionValidation(t *testing.T) {
	cases := []struct {
		name    string
		schemes []SecurityScheme
	}{
		{"missing name", []SecurityScheme{{Type: "apiKey", In: "header", ParamName: "X"}}},
		{"duplicate", []SecurityScheme{securitySchemeKey("a"), securitySchemeKey("a")}},
		{"bad type", []SecurityScheme{{Name: "s", Type: "magic"}}},
		{"apiKey missing in", []SecurityScheme{{Name: "s", Type: "apiKey", ParamName: "X"}}},
		{"apiKey missing param", []SecurityScheme{{Name: "s", Type: "apiKey", In: "header"}}},
		{"http missing scheme", []SecurityScheme{{Name: "s", Type: "http"}}},
	}
	for _, tc := range cases {
		_, err := NewApp(WithSecuritySchemes(tc.schemes...))
		if err == nil {
			t.Fatalf("case %s: expected error", tc.name)
		}
		if !strings.Contains(err.Error(), "security scheme") {
			t.Fatalf("case %s: unexpected error %v", tc.name, err)
		}
	}
}
