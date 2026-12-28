// 订单服务层（docs/design/03 §1.1 垂直切片：service.go）。
// 业务规则与错误码在这里集中裁决；HTTP 层（module.go）只做绑定与转发。
package main

import (
	"github.com/RunningShrimp/ggo/core/contract"
)

func skuPrice(sku string) (int, bool) {
	switch sku {
	case "sku-book":
		return 1200, true
	case "sku-pen":
		return 150, true
	case "sku-laptop":
		return 89800, true
	}
	return 0, false
}

// PermAdmin 允许在同一租户内跨主体读取和操作订单。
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

func (s *OrderService) Create(p contract.Principal, req *CreateOrderReq) (*CreateOrderResp, error) {
	price, ok := skuPrice(req.SKU)
	if !ok {
		return nil, contract.NewError(contract.KindInvalidArgument, CodeOrderUnknownSKU,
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
	s.repo.Save(o)
	resp := CreateOrderResp(toView(o))
	return &resp, nil
}

// canAccess 统一所有权裁决：owner 本人或持有 order:admin。
func canAccess(p contract.Principal, o *Order) bool {
	return o.OwnerID == p.Subject || p.HasPerm(PermAdmin)
}

func (s *OrderService) Get(p contract.Principal, req *GetOrderReq) (*GetOrderResp, error) {
	o, err := s.owned(p, req.ID)
	if err != nil {
		return nil, err
	}
	resp := GetOrderResp(toView(o))
	return &resp, nil
}

func (s *OrderService) List(p contract.Principal, req *ListOrdersReq) (*ListOrdersResp, error) {
	admin := p.HasPerm(PermAdmin)
	orders := s.repo.List(p.Subject, admin)
	items := make([]OrderView, 0, len(orders))
	for i := range orders {
		o := &orders[i]
		if o.Tenant != p.Tenant || (req.Status != "all" && o.Status != req.Status) {
			continue
		}
		items = append(items, toView(o))
	}
	return &ListOrdersResp{Items: items}, nil
}

// Pay 与 Cancel 是互斥的状态迁移：repo 锁内裁决，冲突返回 409 语义错误。
func (s *OrderService) Pay(p contract.Principal, req *OrderActionReq) (*OrderActionResp, error) {
	return s.transition(p, req.ID, StatusPaid)
}

func (s *OrderService) Cancel(p contract.Principal, req *OrderActionReq) (*OrderActionResp, error) {
	return s.transition(p, req.ID, StatusCancelled)
}

func (s *OrderService) transition(p contract.Principal, id, target string) (*OrderActionResp, error) {
	o, err := s.owned(p, id)
	if err != nil {
		return nil, err
	}
	if !s.repo.UpdateStatus(o.ID, StatusPending, target) {
		// 并发迁移的胜者可能已经改变状态，不能用之前的快照描述冲突。
		current, ok := s.repo.Get(id)
		if !ok {
			return nil, contract.NewError(contract.KindNotFound, CodeOrderNotFound, "order "+id+" not found")
		}
		return nil, contract.NewError(contract.KindConflict, CodeOrderState,
			"order "+id+" is "+current.Status+", only "+StatusPending+" can be "+target)
	}
	return &OrderActionResp{ID: id, Status: target}, nil
}

func (s *OrderService) owned(p contract.Principal, id string) (*Order, error) {
	o, ok := s.repo.Get(id)
	if !ok {
		return nil, contract.NewError(contract.KindNotFound, CodeOrderNotFound, "order "+id+" not found")
	}
	if o.Tenant != p.Tenant || !canAccess(p, o) {
		return nil, contract.NewError(contract.KindForbidden, CodeOrderOwnership,
			"order "+id+" does not belong to "+p.Subject)
	}
	return o, nil
}
