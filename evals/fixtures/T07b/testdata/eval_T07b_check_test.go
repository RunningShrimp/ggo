package main

import (
	"strings"
	"testing"

	"github.com/RunningShrimp/ggo/testkit"
)

func TestEvalT07bMetricsCounter(t *testing.T) {
	m := NewOrderModule(NewOrderService(NewOrderRepo()))
	app := testkit.NewApp(t, m)

	// 计数器：一次创建后值为 1（Prometheus 文本格式）。
	app.Post("/v1/orders").AsUser("alice", "order:create").
		JSON(map[string]any{"sku": "sku-book", "quantity": 1}).Do().AssertStatus(201)
	metrics := m.Metrics()
	if !strings.Contains(metrics, "ggo_orders_created_total") {
		t.Fatalf("metrics missing created counter: %s", metrics)
	}
	if !strings.Contains(metrics, "ggo_orders_created_total{} 1") {
		t.Fatalf("created counter must be 1 after one order: %s", metrics)
	}

	// 第二笔创建后值必须为 2（成功才计数，失败不计）。
	app.Post("/v1/orders").AsUser("alice", "order:create").
		JSON(map[string]any{"sku": "sku-pen", "quantity": 2}).Do().AssertStatus(201)
	if !strings.Contains(m.Metrics(), "ggo_orders_created_total{} 2") {
		t.Fatalf("created counter must be 2 after two orders: %s", m.Metrics())
	}
}
