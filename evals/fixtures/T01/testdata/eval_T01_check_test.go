package main

import (
	"testing"

	"github.com/RunningShrimp/ggo/testkit"
)

// TestEvalT01Stats 冻结 T01 行为断言：GET /v1/stats 返回订单计数，
// 且端点显式声明 auth policy（OpenAPI security 非空 = 非匿名）。
func TestEvalT01Stats(t *testing.T) {
	_, app := matrixApp(t)

	resp := app.Get("/v1/stats").AsUser("alice").Do().AssertStatus(200)
	var body map[string]any
	resp.Decode(&body)
	if body["orders"] != float64(1) {
		t.Fatalf("orders = %v, want 1", body["orders"])
	}

	// 显式 auth 声明：docs 快照中 /v1/stats 的 security 必须非空。
	app2, err := buildApp()
	if err != nil {
		t.Fatalf("buildApp: %v", err)
	}
	_, doc := fetchParityDocs(t, app2.Handler())
	paths, _ := doc["paths"].(map[string]any)
	stats, ok := paths["/v1/stats"].(map[string]any)
	if !ok {
		t.Fatal("GET /v1/stats missing from OpenAPI document")
	}
	get, _ := stats["get"].(map[string]any)
	sec, _ := get["security"].([]any)
	if len(sec) == 0 {
		t.Fatal("/v1/stats must declare an explicit auth policy (non-empty security)")
	}
}

// 防止 testkit 导入在裁剪时被误删（matrixApp 的类型依赖）。
var _ = testkit.NewApp