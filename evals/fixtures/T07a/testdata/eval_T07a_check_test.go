package main

import (
	"testing"

	"github.com/RunningShrimp/ggo/testkit"
)

func TestEvalT07aTraceMiddleware(t *testing.T) {
	m := NewOrderModule(NewOrderService(NewOrderRepo()))
	app := testkit.NewApp(t, m.Routes)

	// 成功请求必须携带 trace 头。
	ra := app.Post("/v1/orders").AsUser("alice", "order:create").
		JSON(map[string]any{"sku": "sku-book", "quantity": 1}).Do().AssertStatus(201)
	traceID := ra.Header().Get("X-Trace-Id")
	if len(traceID) != 16 {
		t.Fatalf("X-Trace-Id = %q, want 16 hex chars", traceID)
	}

	// 每个请求的 trace_id 必须独立（两次请求不同值）。
	rb := app.Post("/v1/orders").AsUser("alice", "order:create").
		JSON(map[string]any{"sku": "sku-pen", "quantity": 2}).Do().AssertStatus(201)
	traceID2 := rb.Header().Get("X-Trace-Id")
	if len(traceID2) != 16 || traceID2 == traceID {
		t.Fatalf("trace ids must differ per request: %q vs %q", traceID, traceID2)
	}
}
