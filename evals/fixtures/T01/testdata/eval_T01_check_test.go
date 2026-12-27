package main

import (
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
)

// TestEvalT01Stats 冻结 T01 行为断言：GET /v1/stats 返回订单计数，
// 匿名 401，且端点显式声明非匿名 auth policy。
func TestEvalT01Stats(t *testing.T) {
	_, app := matrixApp(t)

	app.Get("/v1/stats").Do().AssertStatus(401)

	resp := app.Get("/v1/stats").AsUser("alice").Do().AssertStatus(200)
	var body struct {
		Orders int `json:"orders"`
	}
	resp.Decode(&body)
	if body.Orders != 1 {
		t.Fatalf("orders = %d, want 1", body.Orders)
	}

	// 显式 auth 声明：Endpoints() 中 GET /v1/stats 的 Policy 必须为 RequireAuth 或 RequirePerm。
	srv, _, err := buildServer()
	if err != nil {
		t.Fatalf("buildServer: %v", err)
	}
	found := false
	for _, m := range srv.Endpoints() {
		if m.Method == "GET" && m.Pattern == "/v1/stats" {
			found = true
			if m.Policy == contract.PolicyUnset || m.Policy == contract.PolicyPublic {
				t.Fatalf("/v1/stats must declare explicit non-public auth policy, got %v", m.Policy)
			}
		}
	}
	if !found {
		t.Fatal("GET /v1/stats missing from server endpoints")
	}
}
