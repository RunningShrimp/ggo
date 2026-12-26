// 订单仓储层（docs/design/03 §1.1 垂直切片：repo.go）。
// 演示「无孤儿 Goroutine / 状态共享加锁」纪律：唯一互斥点是 sync.RWMutex，
// ID 分配用 atomic，读写均无锁泄漏路径（docs/design/04 §2.1）。
package main

import (
	"fmt"
	"sync"
	"sync/atomic"
)

// Order 是仓储层的持久化模型；对外契约用 contract.go 的视图结构。
type Order struct {
	ID        string
	SKU       string
	Quantity  int
	AmountYen int
	Status    string
	OwnerID   string // 创建者主体（Subject）
	Tenant    string // 创建者租户
}

// OrderRepo 按值存储订单。锁外只传递快照，所有权和租户在保存后不可变。
type OrderRepo struct {
	mu   sync.RWMutex
	seq  atomic.Uint64
	byID map[string]Order
}

func NewOrderRepo() *OrderRepo {
	return &OrderRepo{byID: make(map[string]Order)}
}

func (r *OrderRepo) Save(o *Order) string {
	id := fmt.Sprintf("ord-%06d", r.seq.Add(1))
	o.ID = id
	r.mu.Lock()
	r.byID[id] = *o
	r.mu.Unlock()
	return id
}

func (r *OrderRepo) Get(id string) (*Order, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	o, ok := r.byID[id]
	if !ok {
		return nil, false
	}
	return &o, true
}

// List 只按主体初筛，租户和订单状态由服务层裁决。
func (r *OrderRepo) List(ownerID string, all bool) []Order {
	r.mu.RLock()
	defer r.mu.RUnlock()
	var out []Order
	for _, o := range r.byID {
		if !all && o.OwnerID != ownerID {
			continue
		}
		out = append(out, o)
	}
	return out
}

// UpdateStatus 在锁内完成状态迁移裁决，返回 false 表示当前状态不允许迁移。
func (r *OrderRepo) UpdateStatus(id, from, to string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	o, ok := r.byID[id]
	if !ok || o.Status != from {
		return false
	}
	o.Status = to
	r.byID[id] = o
	return true
}

func (r *OrderRepo) Len() int {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return len(r.byID)
}
