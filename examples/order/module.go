// 订单模块装配层（docs/design/03 §1.1 垂直切片：module.go）。
// 每个端点都显式声明 auth policy（GGO004）；权限边界与所有权校验分层：
// 端点级 RequirePerm 由框架在进入 Handler 前裁决，行级所有权在 service 裁决。
package main

import (
	"context"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
)

// OrderModule 注册订单端点。
type OrderModule struct {
	svc *OrderService
}

func NewOrderModule(svc *OrderService) *OrderModule {
	return &OrderModule{svc: svc}
}

// Routes 在 /v1 Group 下注册订单端点；Group 中间件对组内全部端点生效。
func (m *OrderModule) Routes(s *httpx.Server) {
	v1 := s.Group("/v1")

	httpx.Post(v1, "/orders", m.create,
		httpx.RequirePerm("order:create"),
		httpx.SuccessStatus(201),
	)
	httpx.Get(v1, "/orders", m.list,
		httpx.RequireAuth(),
	)
	httpx.Get(v1, "/orders/{id}", m.get,
		httpx.RequireAuth(),
	)
	httpx.Post(v1, "/orders/{id}/pay", m.pay,
		httpx.RequirePerm("order:pay"),
	)
	httpx.Post(v1, "/orders/{id}/cancel", m.cancel,
		httpx.RequirePerm("order:cancel"),
	)
}

func (m *OrderModule) create(ctx context.Context, req CreateOrderReq) (CreateOrderResp, error) {
	p, _ := contract.PrincipalFromContext(ctx)
	resp, err := m.svc.Create(p, &req)
	if err != nil {
		return CreateOrderResp{}, err
	}
	return *resp, nil
}

func (m *OrderModule) list(ctx context.Context, req ListOrdersReq) (ListOrdersResp, error) {
	p, _ := contract.PrincipalFromContext(ctx)
	resp, err := m.svc.List(p, &req)
	if err != nil {
		return ListOrdersResp{}, err
	}
	return *resp, nil
}

func (m *OrderModule) get(ctx context.Context, req GetOrderReq) (GetOrderResp, error) {
	p, _ := contract.PrincipalFromContext(ctx)
	resp, err := m.svc.Get(p, &req)
	if err != nil {
		return GetOrderResp{}, err
	}
	return *resp, nil
}

func (m *OrderModule) pay(ctx context.Context, req OrderActionReq) (OrderActionResp, error) {
	p, _ := contract.PrincipalFromContext(ctx)
	resp, err := m.svc.Pay(p, &req)
	if err != nil {
		return OrderActionResp{}, err
	}
	return *resp, nil
}

func (m *OrderModule) cancel(ctx context.Context, req OrderActionReq) (OrderActionResp, error) {
	p, _ := contract.PrincipalFromContext(ctx)
	resp, err := m.svc.Cancel(p, &req)
	if err != nil {
		return OrderActionResp{}, err
	}
	return *resp, nil
}
