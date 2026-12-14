package main

import "testing"

// TestEvalT04Ownership 冻结 T04 行为断言：仅 owner 或 order:admin 可读订单。
// 校准契约（evals/fixtures/T04）：越权缺陷起点本测试必须失败，参考补丁必须通过。
func TestEvalT04Ownership(t *testing.T) {
	_, app := matrixApp(t)

	// bob 无任何订单权限：读 alice 的订单必须 403 ORDER_NOT_OWNED。
	app.Get("/v1/orders/ord-000001").AsUser("bob").
		Do().AssertStatus(403).AssertErrorCode("ORDER_NOT_OWNED")

	// bob 持 order:admin：可读。
	app.Get("/v1/orders/ord-000001").AsUser("bob", "order:admin").
		Do().AssertStatus(200)

	// owner 本人：可读。
	app.Get("/v1/orders/ord-000001").AsUser("alice").
		Do().AssertStatus(200)
}