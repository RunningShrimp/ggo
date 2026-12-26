// 契约一致性测试（v0.5 core/httpx 口径）：
// 校验运行期端点元数据（路由集合、鉴权策略、权限串）与真实鉴权门行为一致；
// 缺 AuthVerifier 时 Build() 必须 fail-closed 返回错误。
package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
)

func TestContractParity(t *testing.T) {
	srv, _, err := buildServer()
	if err != nil {
		t.Fatalf("buildServer: %v", err)
	}

	metas := srv.Endpoints()
	if len(metas) != 5 {
		t.Fatalf("order endpoints = %d, want 5", len(metas))
	}
	want := map[string]struct {
		policy contract.AuthPolicy
		perm   string
	}{
		"POST /v1/orders":             {contract.PolicyRequirePerm, "order:create"},
		"GET /v1/orders":              {contract.PolicyRequireAuth, ""},
		"GET /v1/orders/{id}":         {contract.PolicyRequireAuth, ""},
		"POST /v1/orders/{id}/pay":    {contract.PolicyRequirePerm, "order:pay"},
		"POST /v1/orders/{id}/cancel": {contract.PolicyRequirePerm, "order:cancel"},
	}
	for _, m := range metas {
		key := m.Method + " " + m.Pattern
		w, ok := want[key]
		if !ok {
			t.Fatalf("unexpected endpoint %s", key)
		}
		if m.Policy != w.policy || m.Perm != w.perm {
			t.Fatalf("endpoint %s: got policy=%v perm=%q, want policy=%v perm=%q",
				key, m.Policy, m.Perm, w.policy, w.perm)
		}
		delete(want, key)
	}
	if len(want) != 0 {
		t.Fatalf("missing endpoints: %v", want)
	}

	// 声明的凭证位置必须真实有效：缺 X-Demo-User 头被 401 拦截，带头则放行。
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/orders", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("list without demo header status = %d, want 401", rec.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/orders", nil)
	req.Header.Set("X-Demo-User", "alice")
	rec = httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("list with demo header status = %d, want 200", rec.Code)
	}
}

// 缺 AuthVerifier 时 Build() 必须 fail-closed。
func TestContractParityMissingVerifierRefused(t *testing.T) {
	srv, err := httpx.New(httpx.WithAddr("127.0.0.1:0"))
	if err != nil {
		t.Fatalf("httpx.New: %v", err)
	}
	NewOrderModule(NewOrderService(NewOrderRepo())).Routes(srv)
	if err := srv.Build(); err == nil {
		t.Fatal("expected Build() to fail without AuthVerifier")
	}
}
