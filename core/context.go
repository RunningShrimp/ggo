package core

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
	"slices"
	"sync"
)

// Principal 表示当前已认证主体（用户/服务身份与其权限集合）。
type Principal struct {
	Subject string
	Tenant  string
	Roles   []string
	Perms   map[string]struct{}
	Claims  map[string]any
}

// HasPerm 判断主体是否具备指定权限标识。
func (p Principal) HasPerm(perm string) bool {
	_, ok := p.Perms[perm]
	return ok
}

// HasRole 判断主体是否具备指定角色。
func (p Principal) HasRole(role string) bool {
	return slices.Contains(p.Roles, role)
}

// AuthVerifier 由业务/kit 实现并在构造期注入，负责校验请求并返回身份主体。
type AuthVerifier interface {
	Verify(ctx context.Context, r *http.Request) (Principal, error)
}

// 私有 Context Key 规范（docs/design/01 §6.2）：未导出空结构体类型杜绝字符串 Key 冲突，
// 仅用于跨边界请求元数据（RequestID、Principal），严禁传递业务函数参数。
// requestState 将 RequestID 与 Principal 聚合为单个指针槽位，避免额外的 WithValue 分配。
type ctxKeyRequestState struct{}
type ctxKeyPrincipal struct{}

type requestState struct {
	requestID    string
	principal    Principal
	hasPrincipal bool
}

// Context 是 gGo 的请求上下文：封装标准库请求能力与身份/追踪快捷入口，
// 由 sync.Pool 复用并在请求结束时清空引用防止内存泄漏与脏读。
type Context struct {
	ctx          context.Context
	req          *http.Request
	w            http.ResponseWriter
	requestID    string
	traceID      string
	principal    Principal
	hasPrincipal bool
}

// Context 返回贯穿全链路的 context.Context。
func (c *Context) Context() context.Context {
	if c.ctx == nil {
		return context.Background()
	}
	return c.ctx
}

// Request 返回原始请求（只读访问；严禁持有引用跨请求复用）。
func (c *Context) Request() *http.Request { return c.req }

// ResponseHeader 返回响应头（可自定义）。
func (c *Context) ResponseHeader() http.Header {
	if c.w == nil {
		return nil
	}
	return c.w.Header()
}

// RequestID 返回当前请求唯一 ID。
func (c *Context) RequestID() string { return c.requestID }

// TraceID 返回当前 OTel TraceID（从 W3C traceparent 解析，若有）。
func (c *Context) TraceID() string { return c.traceID }

// Principal 返回当前已认证主体；未认证时第二返回值为 false。
func (c *Context) Principal() (Principal, bool) {
	return c.principal, c.hasPrincipal
}

// PathValue 透传 Go 1.22+ 的 r.PathValue。
func (c *Context) PathValue(name string) string {
	if c.req == nil {
		return ""
	}
	return c.req.PathValue(name)
}

// reset 池化清空协议（docs/design/01 §6.1）：归还前清空全部引用字段。
func (c *Context) reset() {
	c.ctx = nil
	c.req = nil
	c.w = nil
	c.requestID = ""
	c.traceID = ""
	c.principal = Principal{}
	c.hasPrincipal = false
}

var contextPool = sync.Pool{New: func() any { return new(Context) }}

func acquireContext() *Context {
	return contextPool.Get().(*Context)
}

func releaseContext(c *Context) {
	c.reset()
	contextPool.Put(c)
}

func bindContext(c *Context, w http.ResponseWriter, r *http.Request) {
	c.ctx = r.Context()
	c.req = r
	c.w = w
	c.requestID = requestIDFromContext(r.Context())
	c.traceID = traceIDFromRequest(r)
}

// newRequestID 生成不可伪造的请求 ID：crypto/rand 而非 math/rand（安全基线 S 类）。
func newRequestID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand 失败属于环境级异常；退化为不可预测性更弱的占位并让上层日志暴露。
		return "req_fallback"
	}
	var buf [4 + 24]byte // "req_" + 12 字节 hex
	copy(buf[:], "req_")
	hex.Encode(buf[4:], b[:])
	return string(buf[:]) // 单次分配替代 EncodeToString+拼接的两次
}

func requestIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if st, ok := ctx.Value(ctxKeyRequestState{}).(*requestState); ok && st != nil {
		return st.requestID
	}
	return ""
}

func contextWithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, ctxKeyRequestState{}, &requestState{requestID: id})
}

// ContextWithPrincipal 将已认证主体写入请求上下文。
// 若上下文已挂载 requestState 且尚未写入主体（dispatch 单次写入快路径），原地写入以避免额外分配；
// 若已有主体（子上下文覆盖），返回新 context.WithValue 避免修改父上下文或引发数据竞态。
func ContextWithPrincipal(ctx context.Context, p Principal) context.Context {
	if st, ok := ctx.Value(ctxKeyRequestState{}).(*requestState); ok && st != nil && !st.hasPrincipal {
		st.principal = p
		st.hasPrincipal = true
		return ctx
	}
	return context.WithValue(ctx, ctxKeyPrincipal{}, p)
}

// PrincipalFromContext 从上下文读取已认证主体；未认证时第二返回值为 false。
// 优先读取 ctxKeyPrincipal{}，使子上下文覆盖生效而不修改父上下文的 requestState。
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	if ctx == nil {
		return Principal{}, false
	}
	if p, ok := ctx.Value(ctxKeyPrincipal{}).(Principal); ok {
		return p, true
	}
	if st, ok := ctx.Value(ctxKeyRequestState{}).(*requestState); ok && st != nil && st.hasPrincipal {
		return st.principal, true
	}
	return Principal{}, false
}

// traceIDFromRequest 解析 W3C TraceContext 的 traceparent 头，提取 32 位十六进制 TraceID。
// core 保持标准库依赖，故仅在头部可解析时提供；kit/obs 接入 OTel 后可注入更完整的传播。
// 直接按规范键查 map（服务端已把入站头规范成首字母大写），绕开 canonicalMIMEHeaderKey
// 的动态分配（"traceparent" 不在 stdlib commonHeader 白名单内）。
func traceIDFromRequest(r *http.Request) string {
	if vals := r.Header["Traceparent"]; len(vals) > 0 && vals[0] != "" {
		parts := splitTraceparent(vals[0])
		if len(parts) == 4 && len(parts[1]) == 32 && isHex(parts[1]) {
			return parts[1]
		}
	}
	return ""
}

// splitTraceparent 按破折号切分且不做任何分配上的重复扫描（热路径友好）。
func splitTraceparent(tp string) []string {
	out := make([]string, 0, 4)
	start := 0
	for i := 0; i < len(tp); i++ {
		if tp[i] == '-' {
			out = append(out, tp[start:i])
			start = i + 1
			if len(out) > 4 {
				return nil
			}
		}
	}
	return append(out, tp[start:])
}

func isHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}
