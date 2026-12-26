// Package testkit 提供 gGo 框架的零端口内存级端到端测试底座
// （docs/harness-and-boundaries.md §2、docs/design/03 §1）。
//
// 直接包装 core.App.Handler()，无需监听真实端口即可完成
// HTTP → 鉴权 → 绑定校验 → 业务逻辑 → 错误映射的完整链路测试，
// 支持数百用例 t.Parallel() 毫秒级并行与 -race 竞态检测。
//
// 边界约束：testkit 仅依赖 core/ 与标准库，绝不反向进入 core 运行时路径。
package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core"
)

// 测试身份头规范：TestAuthVerifier 依据这些请求头构造 Principal，
// 无需生成与验证真实 RSA/JWT 密钥（docs/design/03 §1.1）。
const (
	TestSubjectHeader = "X-GGo-Test-Subject" // 必填：主体 ID
	TestPermsHeader   = "X-GGo-Test-Perms"   // 逗号分隔权限列表
	TestRolesHeader   = "X-GGo-Test-Roles"   // 逗号分隔角色列表
	TestTenantHeader  = "X-GGo-Test-Tenant"  // 租户 ID
)

// TestAuthVerifier 依据测试头构造 core.Principal；
// 缺少 X-GGo-Test-Subject 时返回 401 结构化错误。
type TestAuthVerifier struct{}

// Verify 实现 core.AuthVerifier。
func (TestAuthVerifier) Verify(_ context.Context, r *http.Request) (core.Principal, error) {
	subject := r.Header.Get(TestSubjectHeader)
	if subject == "" {
		return core.Principal{}, core.NewError(core.KindUnauthenticated, "",
			"testkit: missing "+TestSubjectHeader+" header")
	}
	p := core.Principal{
		Subject: subject,
		Tenant:  r.Header.Get(TestTenantHeader),
	}
	if roles := r.Header.Get(TestRolesHeader); roles != "" {
		for _, role := range strings.Split(roles, ",") {
			p.Roles = append(p.Roles, strings.TrimSpace(role))
		}
	}
	if perms := r.Header.Get(TestPermsHeader); perms != "" {
		p.Perms = make(map[string]struct{})
		for _, perm := range strings.Split(perms, ",") {
			if perm = strings.TrimSpace(perm); perm != "" {
				p.Perms[perm] = struct{}{}
			}
		}
	}
	return p, nil
}

// memoryLogHandler 捕获应用结构化日志到环形缓冲：
// 测试通过时静默；失败时经 t.Log 回放全部日志与错误根因。
type memoryLogHandler struct {
	mu  sync.Mutex
	buf []string
	max int
}

func newMemoryLogHandler(max int) *memoryLogHandler { return &memoryLogHandler{max: max} }

func (h *memoryLogHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *memoryLogHandler) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder
	b.WriteString(r.Time.Format("15:04:05.000"))
	b.WriteByte(' ')
	b.WriteString(r.Level.String())
	b.WriteByte(' ')
	b.WriteString(r.Message)
	r.Attrs(func(a slog.Attr) bool {
		b.WriteString(" " + a.Key + "=" + a.Value.String())
		return true
	})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.buf = append(h.buf, b.String())
	if len(h.buf) > h.max {
		h.buf = h.buf[len(h.buf)-h.max:]
	}
	return nil
}

func (h *memoryLogHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *memoryLogHandler) WithGroup(string) slog.Handler      { return h }

func (h *memoryLogHandler) snapshot() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, len(h.buf))
	copy(out, h.buf)
	return out
}

// TestApp 包装内存中的 core.App，提供流式请求构造与契约断言。
type TestApp struct {
	t         testing.TB
	App       *core.App
	logs      *memoryLogHandler
	endpoints map[string]*core.EndpointMeta
}

// NewApp 以默认测试配置构建 TestApp：注入 TestAuthVerifier 与日志捕获器，
// 启动全部模块 OnStart，并在 t.Cleanup 中逆序执行 OnStop。
func NewApp(t testing.TB, mods ...core.Module) *TestApp {
	return NewAppWithOptions(t, core.WithModules(mods...))
}

// NewAppWithOptions 允许追加 core.Option；base 选项在前，
// 调用方提供的 WithLogger / WithAuthVerifier 会覆盖 testkit 默认值。
func NewAppWithOptions(t testing.TB, opts ...core.Option) *TestApp {
	logs := newMemoryLogHandler(256)
	base := []core.Option{
		core.WithLogger(slog.New(logs)),
		core.WithAuthVerifier(TestAuthVerifier{}),
		// 测试身份声明为真实凭证来源：testkit 装配的 app 其 /docs/openapi.json 才能如实生成。
		core.WithSecuritySchemes(core.SecurityScheme{Name: "ggo-test-identity", Type: "apiKey", In: "header", ParamName: TestSubjectHeader, Description: "testkit 测试身份：请求头 X-GGo-Test-Subject 携带主体，X-GGo-Test-Perms 携带逗号分隔权限（仅测试环境）"}),
	}
	ta := &TestApp{t: t, logs: logs, endpoints: make(map[string]*core.EndpointMeta)}
	base = append(base, opts...)
	app, err := core.NewApp(append(base, core.WithMiddleware(ta.captureEndpoint))...)
	if err != nil {
		t.Fatalf("testkit: NewApp: %v", err)
	}
	ta.App = app
	for _, e := range app.Endpoints() {
		ta.endpoints[e.Method+" "+e.Pattern] = &e
	}
	// 模块启动 ctx 必须活到 Cleanup：对齐 core.App.Run 的 app-lifetime 语义。
	// 曾经的实现用 5s WithTimeout + defer cancel，NewAppWithOptions 一返回就把 ctx
	// 取消——任何长期持有该 ctx 的模块（如 kit/jobs.Worker 的工作循环）会在测试
	// 里静默死亡：队列可入队、无人消费、OnStop 还报成功。
	startCtx, startCancel := context.WithCancel(context.Background())
	if err := app.StartModules(startCtx); err != nil {
		startCancel()
		t.Fatalf("testkit: StartModules: %v", err)
	}
	// testkit 不走 Run()（无监听），手动打开就绪闸门，使 /readyz 反映模块健康。
	app.SetReady(true)
	t.Cleanup(func() {
		// 测试结束后先逆序停模块，再取消本次测试的启动上下文。
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		if err := app.StopModules(stopCtx); err != nil {
			t.Errorf("testkit: StopModules: %v", err)
		}
		startCancel()
		if t.Failed() {
			ta.replayLogs()
		}
	})
	return ta
}

// replayLogs 测试失败时回放捕获的结构化日志，缩短排查链路。
func (a *TestApp) replayLogs() {
	a.t.Log("testkit: captured structured logs:\n  " + strings.Join(a.logs.snapshot(), "\n  "))
}

// Logs 返回当前捕获日志的快照副本，供测试显式断言日志内容。
func (a *TestApp) Logs() []string { return a.logs.snapshot() }

// Get 发起 GET 请求。
func (a *TestApp) Get(path string) *RequestBuilder { return newRequest(a, http.MethodGet, path) }

// Post 发起 POST 请求。
func (a *TestApp) Post(path string) *RequestBuilder { return newRequest(a, http.MethodPost, path) }

// Put 发起 PUT 请求。
func (a *TestApp) Put(path string) *RequestBuilder { return newRequest(a, http.MethodPut, path) }

// Patch 发起 PATCH 请求。
func (a *TestApp) Patch(path string) *RequestBuilder { return newRequest(a, http.MethodPatch, path) }

// Delete 发起 DELETE 请求。
func (a *TestApp) Delete(path string) *RequestBuilder {
	return newRequest(a, http.MethodDelete, path)
}

// RequestBuilder 流式构造单条测试请求。
type RequestBuilder struct {
	a      *TestApp
	method string
	path   string
	header http.Header
	body   []byte
}

func newRequest(a *TestApp, method, path string) *RequestBuilder {
	return &RequestBuilder{
		a:      a,
		method: method,
		path:   path,
		header: make(http.Header),
	}
}

// AsUser 模拟已认证主体（无需伪造 JWT 字符串）。
func (r *RequestBuilder) AsUser(userID string, perms ...string) *RequestBuilder {
	r.header.Set(TestSubjectHeader, userID)
	if len(perms) > 0 {
		r.header.Set(TestPermsHeader, strings.Join(perms, ","))
	}
	return r
}

// Anonymous 清除身份头，模拟未认证请求。
func (r *RequestBuilder) Anonymous() *RequestBuilder {
	r.header.Del(TestSubjectHeader)
	r.header.Del(TestPermsHeader)
	r.header.Del(TestRolesHeader)
	r.header.Del(TestTenantHeader)
	return r
}

// Header 追加请求头。
func (r *RequestBuilder) Header(k, v string) *RequestBuilder {
	r.header.Set(k, v)
	return r
}

// JSON 序列化请求体并设置 Content-Type。
func (r *RequestBuilder) JSON(body any) *RequestBuilder {
	b, err := json.Marshal(body)
	if err != nil {
		r.a.t.Fatalf("testkit: JSON marshal: %v", err)
	}
	r.body = b
	r.header.Set("Content-Type", "application/json")
	return r
}

// Raw 设置原始请求体（非 JSON 负载）。
func (r *RequestBuilder) Raw(body []byte) *RequestBuilder {
	r.body = body
	return r
}

// 最内层中间件可读取真实 ServeMux 填写的 Pattern。外层 RequestID
// 中间件会复制请求，Do 持有的原请求读不到分派结果。
type assertionKey struct{}

func (a *TestApp) captureEndpoint(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if matched, ok := req.Context().Value(assertionKey{}).(*atomic.Pointer[core.EndpointMeta]); ok {
			defer func() {
				m := a.endpoints[req.Method+" "+req.Pattern]
				if m == nil && req.Method == http.MethodHead {
					m = a.endpoints[http.MethodGet+" "+req.Pattern]
				}
				matched.Store(m)
			}()
		}
		next.ServeHTTP(w, req)
	})
}

// Do 执行请求：直接调用 app.Handler().ServeHTTP 绕过 TCP 与端口分配。
func (r *RequestBuilder) Do() *ResponseAssertion {
	// 超时中间件可能先于业务处理器返回。断言只读取响应完成时的快照。
	var matched atomic.Pointer[core.EndpointMeta]
	ctx := context.WithValue(context.Background(), assertionKey{}, &matched)
	req := httptest.NewRequestWithContext(ctx, r.method, r.path, bytes.NewReader(r.body))
	req.Header = r.header.Clone()
	rec := httptest.NewRecorder()
	r.a.App.Handler().ServeHTTP(rec, req)
	return &ResponseAssertion{
		a: r.a.t, method: r.method, path: r.path, endpoint: matched.Load(),
		status: rec.Code, body: rec.Body.Bytes(), header: rec.Header().Clone(),
	}
}

// String 实现 fmt.Stringer 便于失败信息定位。
func (r *RequestBuilder) String() string {
	return fmt.Sprintf("%s %s", r.method, r.path)
}
