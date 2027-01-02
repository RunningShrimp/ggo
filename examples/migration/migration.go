// Package migration 提供 P6-01（D 行为等价回放）的 gGo 侧被回放应用。
// 契约与 examples/migration/legacy 的合成外部框架样本逐字冻结：
// 相同路由、状态码、业务码与副作用（docs/agent-queue.md P6-01；外部真实样本未到前
// 仅用于本地等价回放，不构成对外部框架的验证声明）。
package migration

import (
	"context"
	"strconv"
	"sync"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
)

// OrderStore 是最小订单存储：seq 编号 + 状态机（pending → cancelled）。
type OrderStore struct {
	mu     sync.Mutex
	seq    int
	orders map[string]*Order
}

// Order 是存储中的订单事实。
type Order struct {
	ID       string
	SKU      string
	Quantity int
	Status   string
	Owner    string
}

// 订单状态。
const (
	StatusPending   = "pending"
	StatusCancelled = "cancelled"
)

// 稳定业务错误码（与 legacy 样本冻结一致）。
const (
	CodeOrderNotFound = "ORDER_NOT_FOUND"
	CodeNotOwned      = "ORDER_NOT_OWNED"
	CodeInvalidState  = "ORDER_STATE_INVALID"
)

// NewOrderStore 返回空存储。
func NewOrderStore() *OrderStore {
	return &OrderStore{orders: make(map[string]*Order)}
}

// Create 建单并返回。
func (s *OrderStore) Create(owner, sku string, quantity int) *Order {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	o := &Order{
		ID:       "ord-" + strconv.Itoa(s.seq),
		SKU:      sku,
		Quantity: quantity,
		Status:   StatusPending,
		Owner:    owner,
	}
	s.orders[o.ID] = o
	cp := *o
	return &cp
}

// Get 按编号取订单快照，避免并发 Cancel 与调用方读写同一指针产生数据竞态。
func (s *OrderStore) Get(id string) (*Order, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.orders[id]
	if !ok {
		return nil, false
	}
	cp := *o
	return &cp, true
}

// Cancel 仅允许 pending → cancelled；返回是否生效。
func (s *OrderStore) Cancel(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.orders[id]
	if !ok || o.Status != StatusPending {
		return false
	}
	o.Status = StatusCancelled
	return true
}

// Len 返回订单总数（回放效果断言用）。
func (s *OrderStore) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.orders)
}

// Status 返回订单状态；不存在返回空串。
func (s *OrderStore) Status(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o, ok := s.orders[id]; ok {
		return o.Status
	}
	return ""
}

// Module 注册与合成样本冻结的三个端点。
type Module struct {
	store *OrderStore
}

// NewModule 绑定存储。
func NewModule(store *OrderStore) *Module { return &Module{store: store} }

// Routes 声明契约：create 201 / get 需登录 / cancel 需 order:cancel。
func (m *Module) Routes(s *httpx.Server) {
	v1 := s.Group("/v1")
	httpx.Post(v1, "/orders", m.create,
		httpx.RequirePerm("order:create"),
		httpx.SuccessStatus(201),
	)
	httpx.Get(v1, "/orders/{id}", m.get, httpx.RequireAuth())
	httpx.Post(v1, "/orders/{id}/cancel", m.cancel, httpx.RequirePerm("order:cancel"))
}

type CreateReq struct {
	SKU      string `json:"sku" validate:"required,min=1"`
	Quantity int    `json:"quantity" validate:"required,min=1"`
}

type CreateResp struct {
	ID       string `json:"id"`
	SKU      string `json:"sku"`
	Quantity int    `json:"quantity"`
	Status   string `json:"status"`
}

type ActionReq struct {
	ID string `path:"id" validate:"required"`
}

type ActionResp struct {
	ID     string `json:"id"`
	Status string `json:"status"`
}

func (m *Module) create(ctx context.Context, req CreateReq) (CreateResp, error) {
	p, _ := contract.PrincipalFromContext(ctx)
	o := m.store.Create(p.Subject, req.SKU, req.Quantity)
	return CreateResp{ID: o.ID, SKU: o.SKU, Quantity: o.Quantity, Status: o.Status}, nil
}

func (m *Module) get(ctx context.Context, req ActionReq) (ActionResp, error) {
	p, _ := contract.PrincipalFromContext(ctx)
	o, ok := m.store.Get(req.ID)
	if !ok {
		return ActionResp{}, contract.NewError(contract.KindNotFound, CodeOrderNotFound, "order "+req.ID+" not found")
	}
	if o.Owner != p.Subject {
		return ActionResp{}, contract.NewError(
			contract.KindForbidden, CodeNotOwned, "order "+req.ID+" is not owned by "+p.Subject,
		)
	}
	return ActionResp{ID: o.ID, Status: o.Status}, nil
}

func (m *Module) cancel(ctx context.Context, req ActionReq) (ActionResp, error) {
	p, _ := contract.PrincipalFromContext(ctx)
	o, ok := m.store.Get(req.ID)
	if !ok {
		return ActionResp{}, contract.NewError(contract.KindNotFound, CodeOrderNotFound, "order "+req.ID+" not found")
	}
	if o.Owner != p.Subject {
		return ActionResp{}, contract.NewError(
			contract.KindForbidden, CodeNotOwned, "order "+req.ID+" is not owned by "+p.Subject,
		)
	}
	if !m.store.Cancel(req.ID) {
		return ActionResp{}, contract.NewError(
			contract.KindConflict, CodeInvalidState, "only pending orders can be cancelled",
		)
	}
	return ActionResp{ID: o.ID, Status: StatusCancelled}, nil
}
