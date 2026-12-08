// 订单模块契约层（docs/design/03 §1.1 垂直切片：contract.go）。
// 请求/响应结构只用 bind/validate 标签声明绑定源与校验规则；
// 权限策略在 module.go 注册路由时显式声明（GGO001：每个端点必须有 auth policy）。
package main

// 稳定对外错误码（ggo map 错误码清单的来源；kit 层不感知具体取值）。
const (
	CodeOrderNotFound   = "ORDER_NOT_FOUND"
	CodeOrderState      = "ORDER_STATE_INVALID"
	CodeOrderOwnership  = "ORDER_NOT_OWNED"
	CodeOrderUnknownSKU = "ORDER_UNKNOWN_SKU"
)

// 订单状态机：pending → paid | cancelled（不可逆）。
const (
	StatusPending   = "pending"
	StatusPaid      = "paid"
	StatusCancelled = "cancelled"
)

type CreateOrderReq struct {
	SKU      string `json:"sku" validate:"required,min=1,max=64"`
	Quantity int    `json:"quantity" validate:"required,min=1,max=1000"`
}

type CreateOrderResp struct {
	ID        string `json:"id"`
	SKU       string `json:"sku"`
	Quantity  int    `json:"quantity"`
	Status    string `json:"status"`
	AmountYen int    `json:"amount_yen"`
}

type GetOrderReq struct {
	ID string `bind:"path:id" validate:"required"`
}

type GetOrderResp struct {
	ID        string `json:"id"`
	SKU       string `json:"sku"`
	Quantity  int    `json:"quantity"`
	Status    string `json:"status"`
	AmountYen int    `json:"amount_yen"`
}

type ListOrdersReq struct {
	// 可选过滤：不传绑定 default，传了必须合法（oneof 在非零值上裁决）。
	Status string `bind:"query:status,default=all" validate:"oneof=all|pending|paid|cancelled"`
}

type ListOrdersResp struct {
	Items []OrderView `json:"items"`
}

type OrderView struct {
	ID        string `json:"id"`
	SKU       string `json:"sku"`
	Quantity  int    `json:"quantity"`
	Status    string `json:"status"`
	AmountYen int    `json:"amount_yen"`
}

type OrderActionReq struct {
	ID string `bind:"path:id" validate:"required"`
}

type OrderActionResp struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}
