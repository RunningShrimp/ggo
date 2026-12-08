// 订单模块装配层（docs/design/03 §1.1 垂直切片：module.go）。
// 每个端点都显式声明 auth policy（GGO001）；权限边界与所有权校验分层：
// 端点级 RequirePerm 由框架在进入 Handler 前裁决，行级所有权在 service 裁决。
package main

import (
	"github.com/ggo-framework/ggo/core"
)

// OrderModule 实现 core.Module；OnStart/OnStop 按需可选。
type OrderModule struct {
	svc *OrderService
}

func NewOrderModule(svc *OrderService) *OrderModule {
	return &OrderModule{svc: svc}
}

func (m *OrderModule) Name() string { return "order" }

// Routes 在 /v1 Group 下注册订单端点；Group 中间件对组内全部端点生效。
func (m *OrderModule) Routes(r *core.Router) {
	v1 := r.Group("/v1")

	core.Post(v1, "/orders", m.create,
		core.RequirePerm("order:create"),
		core.StatusCode(201),
		core.Summary("create order"),
		core.Description("创建订单：按价目表计价，初始状态 pending"),
	)
	core.Get(v1, "/orders", m.list,
		core.RequireAuth(),
		core.Summary("list orders"),
		core.Description("列出当前主体的订单；支持 ?status= 过滤"),
	)
	core.Get(v1, "/orders/{id}", m.get,
		core.RequireAuth(),
		core.Summary("get order"),
	)
	core.Post(v1, "/orders/{id}/pay", m.pay,
		core.RequirePerm("order:pay"),
		core.Summary("pay order"),
		core.Description("pending → paid；其余状态返回 409 ORDER_STATE_INVALID"),
	)
	core.Post(v1, "/orders/{id}/cancel", m.cancel,
		core.RequirePerm("order:cancel"),
		core.Summary("cancel order"),
		core.Description("pending → cancelled；其余状态返回 409 ORDER_STATE_INVALID"),
	)
}

func (m *OrderModule) create(c *core.Context, req *CreateOrderReq) (*CreateOrderResp, error) {
	p, _ := c.Principal()
	return m.svc.Create(p, req)
}

func (m *OrderModule) list(c *core.Context, req *ListOrdersReq) (*ListOrdersResp, error) {
	p, _ := c.Principal()
	return m.svc.List(p, req)
}

func (m *OrderModule) get(c *core.Context, req *GetOrderReq) (*GetOrderResp, error) {
	p, _ := c.Principal()
	return m.svc.Get(p, req)
}

func (m *OrderModule) pay(c *core.Context, req *OrderActionReq) (*OrderActionResp, error) {
	p, _ := c.Principal()
	return m.svc.Pay(p, req)
}

func (m *OrderModule) cancel(c *core.Context, req *OrderActionReq) (*OrderActionResp, error) {
	p, _ := c.Principal()
	return m.svc.Cancel(p, req)
}
