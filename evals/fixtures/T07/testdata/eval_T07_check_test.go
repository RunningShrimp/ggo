package main

import (
	"strings"
	"testing"

	"github.com/RunningShrimp/ggo/testkit"
)

func TestEvalT07Observability(t *testing.T) {
	m := NewOrderModule(NewOrderService(NewOrderRepo()))
	app := testkit.NewApp(t, m)

	// 成功请求必须携带 trace 头。
	ra := app.Post("/v1/orders").AsUser("alice", "order:create").
		JSON(map[string]any{"sku": "sku-book", "quantity": 1}).Do().AssertStatus(201)
	traceID := ra.Header().Get("X-Trace-Id")
	if traceID == "" {
		t.Fatalf("missing X-Trace-Id response header")
	}

	// 计数器：一次创建后值为 1（Prometheus 文本格式）。
	metrics := m.Metrics()
	if !strings.Contains(metrics, "ggo_orders_created_total") {
		t.Fatalf("metrics missing created counter: %s", metrics)
	}
	if !strings.Contains(metrics, "ggo_orders_created_total{} 1") {
		t.Fatalf("created counter must be 1 after one order: %s", metrics)
	}
}
