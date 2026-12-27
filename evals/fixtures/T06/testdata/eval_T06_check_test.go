package main

import (
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/kit/resilience"
	"github.com/RunningShrimp/ggo/testkit"
)

func TestEvalT06RateLimit(t *testing.T) {
	// 构造期校验必须拒绝非法参数（rate <= 0 或 burst <= 0）。
	if _, err := resilience.NewLocalLimiter(resilience.WithGlobal(0, 5)); err == nil {
		t.Fatal("expected NewLocalLimiter to reject rate=0")
	}

	app := testkit.NewApp(t, NewOrderModule(NewOrderService(NewOrderRepo()), WithCreateRateLimiter(orderCreateRateLimiter(10, 5))).Routes)
	post := func() int {
		return app.Post("/v1/orders").AsUser("alice", "order:create").
			JSON(map[string]any{"sku": "sku-book", "quantity": 1}).Do().Status()
	}

	// 连发 20 个：突发配额内 201，超出后 429（背压显式化）。
	allowed, limited := 0, 0
	for range 20 {
		switch post() {
		case 201:
			allowed++
		case 429:
			limited++
		}
	}
	if allowed < 1 || limited < 1 {
		t.Fatalf("want both pass and limited, allowed=%d limited=%d", allowed, limited)
	}

	// 令牌按 10 rps 回填：等待后恢复 201。
	time.Sleep(400 * time.Millisecond)
	app.Post("/v1/orders").AsUser("alice", "order:create").
		JSON(map[string]any{"sku": "sku-book", "quantity": 1}).Do().AssertStatus(201)

	// 非 POST /v1/orders 不在限流范围。
	app.Get("/v1/orders").AsUser("alice", "order:create").Do().AssertStatus(200)
}
