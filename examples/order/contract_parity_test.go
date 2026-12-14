// 契约一致性测试（docs/roadmap-2027.md 决策 2-B / R3）：
// /docs/openapi.json 必须与运行期端点元数据一致——路由集合、鉴权声明、
// 权限列表与成功状态码逐一对齐；缺安全方案时 fail-closed 拒绝生成。
package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/RunningShrimp/ggo/core"
)

func parityJSON(t *testing.T, v any) any {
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

func expectedSecurity(m core.EndpointMeta) any {
	switch m.AuthPolicy {
	case "public":
		return []any{}
	case "require_perm":
		perms := make([]any, 0, len(m.RequiredPerms))
		for _, p := range m.RequiredPerms {
			perms = append(perms, p)
		}
		return []any{map[string]any{"demo-user": perms}}
	default:
		// require_auth 与 unset 都被鉴权门拦截，文档同样声明凭证来源。
		return []any{map[string]any{"demo-user": []any{}}}
	}
}

func fetchParityDocs(t *testing.T, h http.Handler) (*httptest.ResponseRecorder, map[string]any) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/docs/openapi.json", nil))
	var doc map[string]any
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatalf("openapi not json: %v", err)
		}
	}
	return rec, doc
}

func TestContractParity(t *testing.T) {
	app, err := buildApp()
	if err != nil {
		t.Fatalf("buildApp: %v", err)
	}
	h := app.Handler()

	rec, doc := fetchParityDocs(t, h)
	if rec.Code != http.StatusOK {
		t.Fatalf("openapi status = %d body = %s", rec.Code, rec.Body.String())
	}
	paths, _ := doc["paths"].(map[string]any)
	if paths == nil {
		t.Fatal("openapi missing paths")
	}

	metas := app.Endpoints()
	if len(metas) != 5 {
		t.Fatalf("order endpoints = %d, want 5", len(metas))
	}
	for i, m := range metas {
		pathItem, ok := paths[m.Pattern].(map[string]any)
		if !ok {
			t.Fatalf("parity %d/5: %s %s missing from docs", i+1, m.Method, m.Pattern)
		}
		op, ok := pathItem[strings.ToLower(m.Method)].(map[string]any)
		if !ok {
			t.Fatalf("parity %d/5: %s %s method missing in docs", i+1, m.Method, m.Pattern)
		}
		want := parityJSON(t, expectedSecurity(m))
		if !reflect.DeepEqual(op["security"], want) {
			t.Fatalf("parity %d/5 %s %s: security = %v, want %v", i+1, m.Method, m.Pattern, op["security"], want)
		}
		responses, _ := op["responses"].(map[string]any)
		if _, ok := responses[strconv.Itoa(m.SuccessStatus)]; !ok {
			t.Fatalf("parity %d/5 %s %s: responses missing status %d", i+1, m.Method, m.Pattern, m.SuccessStatus)
		}
	}

	// 声明的凭证位置必须真实有效：缺 X-Demo-User 头被 401 拦截，带头则放行。
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/orders", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("list without demo header status = %d, want 401", rec.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/orders", nil)
	req.Header.Set("X-Demo-User", "alice")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list with demo header status = %d, want 200", rec.Code)
	}
}

// 缺安全方案时 fail-closed：拒绝生成会误导调用方的契约体。
func TestContractParityMissingSchemeRefused(t *testing.T) {
	app, err := core.NewApp(
		core.WithAddr("127.0.0.1:0"),
		core.WithServiceInfo("order-example", "0.1.0"),
		core.WithAuthVerifier(demoVerifier{}),
		core.WithModules(NewOrderModule(NewOrderService(NewOrderRepo()))),
	)
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	rec, doc := fetchParityDocs(t, app.Handler())
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("openapi status = %d, want 503", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "DOCS_GENERATION_REFUSED") {
		t.Fatalf("body missing refusal code: %s", rec.Body.String())
	}
	if doc != nil {
		t.Fatal("refused generation must not publish a contract body")
	}
}

// TestExportSnapshotForR3 从同一实例导出迁移后契约快照，供 R3 前后对照
// 与 cmd/ggo/mcp 的 ggo_contract_snapshot 仓内集成测试使用。环境门控制：
// 缺省 skip，GGO_SNAPSHOT_OUT=<路径> 时落盘。
func TestExportSnapshotForR3(t *testing.T) {
	out := os.Getenv("GGO_SNAPSHOT_OUT")
	if out == "" {
		t.Skip("GGO_SNAPSHOT_OUT not set; set it to refresh docs/api-freeze/openapi-post-migration.json")
	}
	app, err := buildApp()
	if err != nil {
		t.Fatalf("buildApp: %v", err)
	}
	rec, doc := fetchParityDocs(t, app.Handler())
	if rec.Code != http.StatusOK {
		t.Fatalf("docs must render, got %d", rec.Code)
	}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	if err := os.WriteFile(out, b, 0o644); err != nil {
		t.Fatalf("write snapshot: %v", err)
	}
}
