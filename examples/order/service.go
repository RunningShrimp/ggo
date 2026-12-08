// 订单服务层（docs/design/03 §1.1 垂直切片：service.go）。
// 业务规则与错误码在这里集中裁决；HTTP 层（module.go）只做绑定与转发。
package main

import (
	"github.com/ggo-framework/ggo/core"
)

// skuPrices 演示价目表；生产环境由配置中心或定价服务提供。
var skuPrices = map[string]int{
	"sku-book":   1200,
	"sku-pen":    150,
	"sku-laptop": 89800,
}

// PermAdmin 允许跨主体读取/操作订单的管理权限。
const PermAdmin = "order:admin"

type OrderService struct {
	repo *OrderRepo
}

func NewOrderService(repo *OrderRepo) *OrderService {
	return &OrderService{repo: repo}
}

func toView(o *Order) OrderView {
	return OrderView{ID: o.ID, SKU: o.SKU, Quantity: o.Quantity, Status: o.Status, AmountYen: o.AmountYen}
}

func (s *OrderService) Create(p core.Principal, req *CreateOrderReq) (*CreateOrderResp, error) {
	price, ok := skuPrices[req.SKU]
	if !ok {
		return nil, core.NewError(core.KindInvalidArgument, CodeOrderUnknownSKU,
			"unknown sku: "+req.SKU)
	}
	o := &Order{
		SKU:       req.SKU,
		Quantity:  req.Quantity,
		AmountYen: price * req.Quantity,
		Status:    StatusPending,
		OwnerID:   p.Subject,
		Tenant:    p.Tenant,
	}
	return &CreateOrderResp{
		ID: s.repo.Save(o), SKU: o.SKU, Quantity: o.Quantity,
		Status: o.Status, AmountYen: o.AmountYen,
	}, nil
}

// canAccess 统一所有权裁决：owner 本人或持有 order:admin。
func canAccess(p core.Principal, o *Order) bool {
	return o.OwnerID == p.Subject || p.HasPerm(PermAdmin)
}

func (s *OrderService) Get(p core.Principal, req *GetOrderReq) (*GetOrderResp, error) {
	o, ok := s.repo.Get(req.ID)
	if !ok {
		return nil, core.NewError(core.KindNotFound, CodeOrderNotFound, "order "+req.ID+" not found")
	}
	if !canAccess(p, o) {
		return nil, core.NewError(core.KindForbidden, CodeOrderOwnership,
			"order "+req.ID+" does not belong to "+p.Subject)
	}
	v := toView(o)
	return &GetOrderResp{ID: v.ID, SKU: v.SKU, Quantity: v.Quantity, Status: v.Status, AmountYen: v.AmountYen}, nil
}

func (s *OrderService) List(p core.Principal, req *ListOrdersReq) (*ListOrdersResp, error) {
	admin := p.HasPerm(PermAdmin)
	orders := s.repo.List(p.Subject, admin)
	items := make([]OrderView, 0, len(orders))
	for _, o := range orders {
		if req.Status != "all" && o.Status != req.Status {
			continue
		}
		items = append(items, toView(o))
	}
	return &ListOrdersResp{Items: items}, nil
}

// Pay 与 Cancel 是互斥的状态迁移：repo 锁内裁决，冲突返回 409 语义错误。
func (s *OrderService) Pay(p core.Principal, req *OrderActionReq) (*OrderActionResp, error) {
	o, err := s.owned(p, req.ID)
	if err != nil {
		return nil, err
	}
	if !s.repo.UpdateStatus(o.ID, StatusPending, StatusPaid) {
		return nil, core.NewError(core.KindConflict, CodeOrderState,
			"order "+o.ID+" is "+o.Status+", only "+StatusPending+" can be paid")
	}
	return &OrderActionResp{ID: o.ID, Status: StatusPaid}, nil
}

func (s *OrderService) Cancel(p core.Principal, req *OrderActionReq) (*OrderActionResp, error) {
	o, err := s.owned(p, req.ID)
	if err != nil {
		return nil, err
	}
	if !s.repo.UpdateStatus(o.ID, StatusPending, StatusCancelled) {
		return nil, core.NewError(core.KindConflict, CodeOrderState,
			"order "+o.ID+" is "+o.Status+", only "+StatusPending+" can be cancelled")
	}
	return &OrderActionResp{ID: o.ID, Status: StatusCancelled}, nil
}

func (s *OrderService) owned(p core.Principal, id string) (*Order, error) {
	o, ok := s.repo.Get(id)
	if !ok {
		return nil, core.NewError(core.KindNotFound, CodeOrderNotFound, "order "+id+" not found")
	}
	if !canAccess(p, o) {
		return nil, core.NewError(core.KindForbidden, CodeOrderOwnership,
			"order "+id+" does not belong to "+p.Subject)
	}
	return o, nil
}
