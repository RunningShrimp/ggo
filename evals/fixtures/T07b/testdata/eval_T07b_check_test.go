package main

import (
	"regexp"
	"testing"

	"github.com/RunningShrimp/ggo/testkit"
)

var (
	reOrdersCreated1 = regexp.MustCompile(`(?m)^ggo_orders_created_total(?:\{\})?\s+1(?:\.0)?$`)
	reOrdersCreated2 = regexp.MustCompile(`(?m)^ggo_orders_created_total(?:\{\})?\s+2(?:\.0)?$`)
)

func TestEvalT07bMetricsCounter(t *testing.T) {
	m := NewOrderModule(NewOrderService(NewOrderRepo()))
	app := testkit.NewApp(t, m.Routes)

	// 计数器：一次创建后值为 1（Prometheus 文本格式）。
	app.Post("/v1/orders").AsUser("alice", "order:create").
		JSON(map[string]any{"sku": "sku-book", "quantity": 1}).Do().AssertStatus(201)
	metrics := m.Metrics()
	if !reOrdersCreated1.MatchString(metrics) {
		t.Fatalf("created counter must be 1 after one order: %s", metrics)
	}

	// 失败创建（未知 SKU）不得递增计数器。
	app.Post("/v1/orders").AsUser("alice", "order:create").
		JSON(map[string]any{"sku": "sku-unknown", "quantity": 1}).Do().AssertStatus(400)
	if !reOrdersCreated1.MatchString(m.Metrics()) {
		t.Fatalf("created counter must stay 1 after failed order: %s", m.Metrics())
	}

	// 第二笔成功创建后值必须为 2。
	app.Post("/v1/orders").AsUser("alice", "order:create").
		JSON(map[string]any{"sku": "sku-pen", "quantity": 2}).Do().AssertStatus(201)
	if !reOrdersCreated2.MatchString(m.Metrics()) {
		t.Fatalf("created counter must be 2 after two orders: %s", m.Metrics())
	}
}
