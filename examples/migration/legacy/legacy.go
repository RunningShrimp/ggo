// Package legacy 是 P6-01（D 行为等价回放）的合成外部框架样本替身。
// SYNTHETIC：这不是真实 chi/echo 迁移样本——在外部真实样本未获授权前（roadmap-phase-6.md
// D 验收），本包用纯标准库 net/http 复刻同一份冻结契约（路由形态、状态码、业务码、副作用），
// 供 TestReplay 做本地等价回放。不得据此宣称已验证外部框架。
package legacy

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
)

// Store 与 gGo 侧 OrderStore 同构：seq 编号 + pending → cancelled 状态机。
type Store struct {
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

// NewStore 返回空存储。
func NewStore() *Store {
	return &Store{orders: make(map[string]*Order)}
}

// Create 建单并返回。
func (s *Store) Create(owner, sku string, quantity int) *Order {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seq++
	o := &Order{
		ID:       "ord-" + strconv.Itoa(s.seq),
		SKU:      sku,
		Quantity: quantity,
		Status:   "pending",
		Owner:    owner,
	}
	s.orders[o.ID] = o
	cp := *o
	return &cp
}

// Get 按编号取订单快照，避免并发 Cancel 与调用方读写同一指针产生数据竞态。
func (s *Store) Get(id string) (*Order, bool) {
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
func (s *Store) Cancel(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	o, ok := s.orders[id]
	if !ok || o.Status != "pending" {
		return false
	}
	o.Status = "cancelled"
	return true
}

// Len 返回订单总数（回放效果断言用）。
func (s *Store) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.orders)
}

// Status 返回订单状态；不存在返回空串。
func (s *Store) Status(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if o, ok := s.orders[id]; ok {
		return o.Status
	}
	return ""
}

// 与 gGo 侧冻结一致的业务错误码。
const (
	codeNotFound         = "ORDER_NOT_FOUND"
	codeNotOwned         = "ORDER_NOT_OWNED"
	codeInvalidState     = "ORDER_STATE_INVALID"
	codeValidationFailed = "VALIDATION_FAILED"
	codeInvalidArgument  = "INVALID_ARGUMENT"
	codeUnauth           = "UNAUTHENTICATED"
	codeForbidden        = "FORBIDDEN"
)

// 鉴权头：与 testkit 注入的 gGo 侧头同名同语义（perms 逗号分隔）。
const (
	hdrSubject = "X-GGo-Test-Subject"
	hdrPerms   = "X-GGo-Test-Perms"
)

type identity struct {
	subject string
	perms   map[string]bool
}

// Handler 返回合成外部框架样本的 HTTP 处理器：同一契约的直白复刻。
func Handler(store *Store) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/orders", func(w http.ResponseWriter, r *http.Request) {
		id := authenticate(w, r, "order:create")
		if id == nil {
			return
		}
		var body struct {
			SKU      string `json:"sku"`
			Quantity int    `json:"quantity"`
		}
		if !decodeBody(w, r, &body) {
			return
		}
		if body.SKU == "" || body.Quantity < 1 {
			// 与 v0.5 httpx 校验层冻结一致：422 VALIDATION_FAILED。
			writeError(w, http.StatusUnprocessableEntity, codeValidationFailed, "request validation failed")
			return
		}
		o := store.Create(id.subject, body.SKU, body.Quantity)
		writeOK(w, http.StatusCreated, map[string]any{
			"id": o.ID, "sku": o.SKU, "quantity": o.Quantity, "status": o.Status,
		})
	})
	mux.HandleFunc("GET /v1/orders/{id}", func(w http.ResponseWriter, r *http.Request) {
		id := authenticate(w, r, "")
		if id == nil {
			return
		}
		o, ok := store.Get(r.PathValue("id"))
		if !ok {
			writeError(w, http.StatusNotFound, codeNotFound, "order not found")
			return
		}
		if o.Owner != id.subject {
			writeError(w, http.StatusForbidden, codeNotOwned, "order is not owned by "+id.subject)
			return
		}
		writeOK(w, http.StatusOK, map[string]any{"id": o.ID, "status": o.Status})
	})
	mux.HandleFunc("POST /v1/orders/{id}/cancel", func(w http.ResponseWriter, r *http.Request) {
		id := authenticate(w, r, "order:cancel")
		if id == nil {
			return
		}
		o, ok := store.Get(r.PathValue("id"))
		if !ok {
			writeError(w, http.StatusNotFound, codeNotFound, "order not found")
			return
		}
		if o.Owner != id.subject {
			writeError(w, http.StatusForbidden, codeNotOwned, "order is not owned by "+id.subject)
			return
		}
		if !store.Cancel(o.ID) {
			writeError(w, http.StatusConflict, codeInvalidState, "only pending orders can be cancelled")
			return
		}
		writeOK(w, http.StatusOK, map[string]any{"id": o.ID, "status": "cancelled"})
	})
	return mux
}

// authenticate 复刻 gGo 鉴权门语义：缺 subject 401；requirePerm 非空且未持权 403。
func authenticate(w http.ResponseWriter, r *http.Request, requirePerm string) *identity {
	subject := r.Header.Get(hdrSubject)
	if subject == "" {
		writeError(w, http.StatusUnauthorized, codeUnauth, "missing "+hdrSubject+" header")
		return nil
	}
	perms := make(map[string]bool)
	for _, p := range strings.Split(r.Header.Get(hdrPerms), ",") {
		if p = strings.TrimSpace(p); p != "" {
			perms[p] = true
		}
	}
	if requirePerm != "" && !perms[requirePerm] {
		writeError(w, http.StatusForbidden, codeForbidden, "missing permission "+requirePerm)
		return nil
	}
	return &identity{subject: subject, perms: perms}
}

func decodeBody(w http.ResponseWriter, r *http.Request, target any) bool {
	if err := json.NewDecoder(r.Body).Decode(target); err != nil {
		writeError(w, http.StatusBadRequest, codeInvalidArgument, "invalid JSON body")
		return false
	}
	return true
}

// writeOK 复刻冻结的成功契约：裸数据对象（core 直接写出 handler 响应，无信封）。
func writeOK(w http.ResponseWriter, status int, data map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

// writeError 复刻冻结的错误信封：{"error":{"code":...,"message":...}}。
func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	err := map[string]any{"message": message}
	if code != "" {
		err["code"] = code
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"error": err})
}
