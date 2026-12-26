package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// App 是 gGo 服务实例：路由注册表 + 生命周期 + 统一编码流水线。
// 构造唯一入口 NewApp；运行唯一入口 Run（或组合 StartModules/Handler 自主托管）。
type App struct {
	mux       *http.ServeMux
	handler   http.Handler
	endpoints []*endpoint
	buildErrs []error

	// routes 按「路径模板 → 方法 → 端点」组织：mux 只挂模板级 dispatcher，
	// 方法分派与结构化 405 由框架接管（docs/design/01 §4）。
	routes map[string]map[string]*endpoint

	modules []Module

	addr            string
	logger          *slog.Logger
	shutdownTimeout time.Duration
	readHeaderTime  time.Duration
	readTimeout     time.Duration
	writeTimeout    time.Duration
	idleTimeout     time.Duration
	maxHeaderBytes  int
	maxBodyBytes    int64
	userMws         []Middleware
	errorMapper     ErrorMapper
	auth            AuthVerifier
	namedAuth       map[string]AuthVerifier
	strictAuth      bool
	drainDelay      time.Duration
	envelope        bool
	serviceTitle    string
	securitySchemes []SecurityScheme
	serviceVersion  string

	ready   atomic.Bool
	modsMu  sync.Mutex
	started int // modules[:started] 已按顺序完成启动（含仅有 OnStop 的模块）
}

// ErrorMapper 允许业务把任意 error 映射为 *Error（未知错误兜底前的最后一站）。
type ErrorMapper func(err error) *Error

// Option 是 NewApp 的函数式选项；全部返回 error 以在构造期暴露非法配置。
type Option func(*App) error

// WithAddr 设置监听地址（如 ":8080"）。
func WithAddr(addr string) Option {
	return func(a *App) error {
		if addr == "" {
			return errors.New("core: WithAddr requires a non-empty address")
		}
		a.addr = addr
		return nil
	}
}

// WithLogger 注入 slog.Logger；nil 视为非法（结构化日志是硬性要求）。
func WithLogger(l *slog.Logger) Option {
	return func(a *App) error {
		if l == nil {
			return errors.New("core: WithLogger requires a non-nil *slog.Logger")
		}
		a.logger = l
		return nil
	}
}

// WithShutdownTimeout 设置优雅停机总预算（Shutdown 60% + OnStop 40%）。
func WithShutdownTimeout(d time.Duration) Option {
	return func(a *App) error {
		if d <= 0 {
			return errors.New("core: WithShutdownTimeout requires a positive duration")
		}
		a.shutdownTimeout = d
		return nil
	}
}

// WithServerTimeouts 显式设置 HTTP 服务器超时（安全基线：禁止零超时上生产）。
func WithServerTimeouts(readHeader, read, write, idle time.Duration) Option {
	return func(a *App) error {
		if readHeader <= 0 || read <= 0 || write <= 0 || idle <= 0 {
			return errors.New("core: WithServerTimeouts requires all four positive durations")
		}
		a.readHeaderTime, a.readTimeout, a.writeTimeout, a.idleTimeout = readHeader, read, write, idle
		return nil
	}
}

// WithMaxBodyBytes 设置全局请求体上限（默认 1MB）。
func WithMaxBodyBytes(n int64) Option {
	return func(a *App) error {
		if n <= 0 {
			return errors.New("core: WithMaxBodyBytes requires a positive limit")
		}
		a.maxBodyBytes = n
		return nil
	}
}

// WithMaxHeaderBytes 设置请求头内存上限（默认 1MB）。
func WithMaxHeaderBytes(n int) Option {
	return func(a *App) error {
		if n <= 0 {
			return errors.New("core: WithMaxHeaderBytes requires a positive limit")
		}
		a.maxHeaderBytes = n
		return nil
	}
}

// WithModules 注册功能模块；Routes 在 NewApp 内按序执行。
func WithModules(mods ...Module) Option {
	return func(a *App) error {
		for i, m := range mods {
			if m == nil {
				return fmt.Errorf("core: WithModules: module %d is nil", i)
			}
			if strings.TrimSpace(m.Name()) == "" {
				return fmt.Errorf("core: WithModules: module %d (%T) has an empty name", i, m)
			}
		}
		a.modules = append(a.modules, mods...)
		return nil
	}
}

// WithMiddleware 追加全局中间件（在内置 Recover/RequestID/MaxBody/AccessLog 之后执行）。
// NewApp 在 OnStart 前包装一次，依赖启动钩子的资源须在处理请求时读取。
func WithMiddleware(mws ...Middleware) Option {
	return func(a *App) error {
		for _, mw := range mws {
			if mw == nil {
				return errors.New("core: WithMiddleware requires non-nil middleware")
			}
			a.userMws = append(a.userMws, mw)
		}
		return nil
	}
}

// WithErrorMapper 注册业务错误映射器。
func WithErrorMapper(m ErrorMapper) Option {
	return func(a *App) error {
		if m == nil {
			return errors.New("core: WithErrorMapper requires a non-nil mapper")
		}
		a.errorMapper = m
		return nil
	}
}

// WithAuthVerifier 注册单一身份校验器。多个方案请使用 WithAuthScheme。
func WithAuthVerifier(v AuthVerifier) Option {
	return func(a *App) error {
		if nilVerifier(v) {
			return errors.New("core: WithAuthVerifier requires a non-nil verifier")
		}
		a.auth = v
		return nil
	}
}

// WithStrictAuth 控制严格鉴权模式（默认开启）：存在未声明策略的端点时 NewApp 失败。
func WithStrictAuth(strict bool) Option {
	return func(a *App) error {
		a.strictAuth = strict
		return nil
	}
}

// WithDrainDelay 设置收到停止信号后、拒绝新流量前的排空延迟（默认 0）。
func WithDrainDelay(d time.Duration) Option {
	return func(a *App) error {
		if d < 0 {
			return errors.New("core: WithDrainDelay requires a non-negative duration")
		}
		a.drainDelay = d
		return nil
	}
}

// WithResponseEnvelope 将成功响应包为 {"data": ...}（默认直接序列化 Resp）。
func WithResponseEnvelope(envelope bool) Option {
	return func(a *App) error {
		a.envelope = envelope
		return nil
	}
}

// WithServiceInfo 设置服务名与版本（OpenAPI 文档用）。
func WithServiceInfo(title, version string) Option {
	return func(a *App) error {
		a.serviceTitle, a.serviceVersion = title, version
		return nil
	}
}

// NewApp 是构造唯一入口：应用选项 → 执行模块路由注册 → 严格校验（fail-fast）。
// 任何注册/配置错误以 errors.Join 聚合返回，绝不带病启动。
func NewApp(opts ...Option) (*App, error) {
	a := &App{
		mux:             http.NewServeMux(),
		routes:          map[string]map[string]*endpoint{},
		addr:            ":8080",
		logger:          slog.New(slog.NewJSONHandler(os.Stderr, nil)),
		shutdownTimeout: 15 * time.Second,
		readHeaderTime:  5 * time.Second,
		readTimeout:     15 * time.Second,
		writeTimeout:    30 * time.Second,
		idleTimeout:     60 * time.Second,
		maxHeaderBytes:  1 << 20,
		maxBodyBytes:    1 << 20,
		strictAuth:      true,
		serviceTitle:    "gGo service",
		serviceVersion:  "0.0.0",
	}
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		if err := opt(a); err != nil {
			return nil, err
		}
	}
	// 命名模式下每个校验器恰好对应一条方案声明，拒绝混入旧选项，顺序无关。
	if a.namedAuth != nil && (a.auth != nil || len(a.securitySchemes) != len(a.namedAuth)) {
		return nil, errors.New("core: cannot mix WithAuthScheme with WithAuthVerifier or WithSecuritySchemes")
	}
	// 所有 WithModules 共享一个命名空间，重复时不执行任何模块的 Routes。
	names := make(map[string]bool, len(a.modules))
	for _, m := range a.modules {
		name := m.Name()
		if names[name] {
			return nil, fmt.Errorf("core: WithModules: duplicate module name %q", name)
		}
		names[name] = true
	}
	// 模块路由注册（启动期一次）。
	for _, m := range a.modules {
		a.logger.Info("module routes", "module", m.Name())
		m.Routes(a.newRouter())
	}
	// 注册期错误聚合。
	if errs := errors.Join(a.buildErrs...); errs != nil {
		return nil, fmt.Errorf("core: route registration failed:\n%w", errs)
	}
	// 严格鉴权：全部端点必须显式声明策略。
	var unset []string
	missingVerifier := false
	for _, e := range a.endpoints {
		switch e.meta.AuthPolicy {
		case PolicyUnset.String():
			loc := ""
			if e.meta.SourceFile != "" {
				loc = fmt.Sprintf(" (declared at %s:%d)", e.meta.SourceFile, e.meta.SourceLine)
			}
			unset = append(unset, fmt.Sprintf("%s %s%s has no explicit auth policy", e.meta.Method, e.meta.Pattern, loc))
		case PolicyRequireAuth.String(), PolicyRequirePerm.String():
			missingVerifier = missingVerifier || e.verifier == nil
		}
	}
	if a.strictAuth && len(unset) > 0 {
		return nil, fmt.Errorf("core: strict auth policy violation:\n  %s",
			strings.Join(unset, "\n  "))
	}
	if missingVerifier {
		return nil, errors.New("core: endpoints declare RequireAuth/RequirePerm but no WithAuthVerifier was provided")
	}
	a.mountSystemRoutes()
	// 兜底 404：未命中任何模板的路径返回结构化 JSON（mux 挂载在所有具体模板之后）。
	a.mux.Handle("/", a.notFoundHandler())
	global := []Middleware{
		RequestIDMiddleware(),
		AccessLogMiddleware(a.logger),
		RecoverMiddleware(a.logger),
		MaxBodyMiddleware(a.maxBodyBytes),
	}
	a.handler = chainMiddleware(a.mux, append(global, a.userMws...))
	return a, nil
}

// newRouter 为每个模块创建带模块级中间件承载的 Router。
func (a *App) newRouter() *Router { return &Router{app: a} }

// compilePlanFor 在泛型上下文编译绑定计划与 Schema（启动期一次，热路径零反射）。
// 编译失败时记录 buildErrs 并返回 nil；调用方必须中止该端点注册。
func compilePlanFor[Req, Resp any](a *App, pattern string) *bindPlan {
	reqT := reflect.TypeFor[Req]()
	respT := reflect.TypeFor[Resp]()
	plan, err := compileBindPlan(reqT, pattern)
	if err != nil {
		a.buildErrs = append(a.buildErrs, fmt.Errorf("core: %s %s: bind plan: %w", pattern, reqT, err))
		return nil
	}
	plan.respType = respT.String()
	plan.respEmpty = respT == reflect.TypeFor[Empty]()
	plan.reqSchema = deriveSchema(reqT, map[reflect.Type]bool{})
	plan.respSchema = deriveSchema(respT, map[reflect.Type]bool{})
	return plan
}

// compileAndRegister 是泛型注册的统一入口：bind/validate/invoke 全部在泛型闭包内完成，
// 热路径从 new(Req) 到 Handler 调用全程零反射。
func compileAndRegister[Req, Resp any](r *Router, method, pattern string, h Handler[Req, Resp], opts []EndpointOption) {
	pattern = joinPattern(r.prefix, pattern)
	plan := compilePlanFor[Req, Resp](r.app, pattern)
	if plan == nil {
		return
	}
	handle := func(r *http.Request, c *Context) (any, error) {
		req := new(Req)
		if !plan.reqEmpty {
			if plan.hasJSONBody && r.Body != nil && r.ContentLength != 0 {
				if err := decodeJSON(r, req); err != nil {
					return nil, err // MaxBytesError 由 resolveError 映射 413
				}
			}
			ptr := unsafePointerOf(req)
			if vs := plan.bind(r, ptr); len(vs) > 0 {
				return nil, invalidWithViolations(vs)
			}
			if vs := plan.validate(ptr, req); len(vs) > 0 {
				return nil, invalidWithViolations(vs)
			}
			if vs := plan.validateWithContext(r.Context(), req); len(vs) > 0 {
				return nil, invalidWithViolations(vs)
			}
		}
		return h(c, req)
	}
	r.register(method, pattern, nil, plan, handle, opts)
}

// invalidWithViolations 把字段级校验结果打包为 400 结构化错误。
func invalidWithViolations(vs []FieldViolation) *Error {
	return NewError(KindInvalidArgument, "", "request validation failed").WithViolations(vs...)
}

// register 落盘端点：源码位置 → 选项 → 模板路由表 → mux。
// mux 只按路径模板注册一次；方法分派由 dispatchTemplate 运行期完成，
// 以保证 405 响应同样是结构化 JSON（mux 内建 405 是纯文本，不可接受）。
func (r *Router) register(method, pattern string, raw http.Handler, plan *bindPlan, handle handleFunc, opts []EndpointOption) {
	e := &endpoint{plan: plan, raw: raw, handle: handle}
	e.meta.Method = method
	e.meta.Pattern = pattern
	e.meta.SuccessStatus = http.StatusOK
	if plan != nil && plan.respEmpty {
		e.meta.SuccessStatus = http.StatusNoContent
	}
	if file, line := callerLocation(); file != "" {
		e.meta.SourceFile, e.meta.SourceLine = file, line
	}
	if plan != nil {
		e.meta.ReqType = plan.reqType
		e.meta.RespType = plan.respType
		e.meta.ReqSchema = plan.reqSchema
		e.meta.RespSchema = plan.respSchema
	}
	for _, o := range opts {
		if o.route == nil {
			continue
		}
		previousPolicy := e.meta.AuthPolicy
		if err := o.route(e); err != nil {
			r.app.buildErrs = append(r.app.buildErrs,
				fmt.Errorf("core: %s %s: bad endpoint option: %w", method, pattern, err))
			return
		}
		if previousPolicy != "" && previousPolicy != e.meta.AuthPolicy {
			r.app.buildErrs = append(r.app.buildErrs, fmt.Errorf("core: %s %s: conflicting auth policies", method, e.meta.Pattern))
			return
		}
	}
	if e.meta.AuthPolicy == "" {
		e.meta.AuthPolicy = PolicyUnset.String()
	}
	if err := r.app.bindAuth(e); err != nil {
		r.app.buildErrs = append(r.app.buildErrs, fmt.Errorf("core: %s %s: %w", method, e.meta.Pattern, err))
		return
	}
	tmpl := e.meta.Pattern
	if tmpl == "/" {
		r.app.buildErrs = append(r.app.buildErrs,
			fmt.Errorf("core: %s %s: the root pattern \"/\" is reserved for the framework fallback", method, pattern))
		return
	}
	a := r.app
	if m, ok := a.routes[tmpl]; ok {
		if _, dup := m[method]; dup {
			a.buildErrs = append(a.buildErrs,
				fmt.Errorf("core: duplicate route %s %s", method, tmpl))
			return
		}
		m[method] = e
	} else {
		a.routes[tmpl] = map[string]*endpoint{method: e}
		// 模板首个端点：挂 mux（恢复 panic 为启动错误，fail-fast）。
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					a.buildErrs = append(a.buildErrs,
						fmt.Errorf("core: route conflict on %s: %v", tmpl, rec))
					delete(a.routes, tmpl)
				}
			}()
			a.mux.Handle(tmpl, a.dispatchTemplate(tmpl))
		}()
	}
	a.endpoints = append(a.endpoints, e)
	// 端点最终处理器：dispatch 外层包组中间件（注册期预构建，运行期零分配）。
	e.serve = chainMiddleware(a.dispatch(e), r.groupMws)
}

// dispatchTemplate 按方法分派模板内端点；未命中方法时返回结构化 405 + Allow。
// HEAD 回落到 GET 端点（HTTP 语义：HEAD 响应头应与 GET 一致）。
func (a *App) dispatchTemplate(tmpl string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := a.routes[tmpl]
		e, ok := m[r.Method]
		if !ok && r.Method == http.MethodHead {
			e, ok = m[http.MethodGet]
		}
		if !ok {
			allow := make([]string, 0, len(m))
			for method := range m {
				allow = append(allow, method)
			}
			slices.Sort(allow)
			w.Header().Set("Allow", strings.Join(allow, ", "))
			writeError(w, r, NewError(KindNotFound, "METHOD_NOT_ALLOWED",
				fmt.Sprintf("method %s is not allowed for %s", r.Method, r.URL.Path)),
				http.StatusMethodNotAllowed, requestIDFromContext(r.Context()), traceIDFromRequest(r), false, a.logger)
			return
		}
		e.serve.ServeHTTP(w, r)
	})
}

// dispatch 构建单个端点的完整请求流水线：
// Context 池 → 端点超时 → Auth Gate → bind/validate（泛型闭包内）→ 统一编码。
func (a *App) dispatch(e *endpoint) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := acquireContext()
		defer releaseContext(c)

		// 端点级超时。
		if e.meta.TimeoutMs > 0 {
			ctx, cancel := context.WithTimeout(r.Context(), time.Duration(e.meta.TimeoutMs)*time.Millisecond)
			defer cancel()
			r = r.WithContext(ctx)
		}
		bindContext(c, w, r)

		// Auth Gate（策略已在启动期校验；运行期 Unset 一律拒绝——防御深度）。
		switch e.meta.AuthPolicy {
		case PolicyPublic.String():
			// 匿名放行
		case PolicyRequireAuth.String(), PolicyRequirePerm.String():
			p, err := e.verifier.Verify(r.Context(), r)
			if err != nil {
				ge, status := resolveError(err, a.errorMapper)
				if ge.Kind == KindInternal && ge.Code == "INTERNAL_ERROR" {
					ge = Unauthenticatedf("authentication required").WithCause(err)
					status = http.StatusUnauthorized
				}
				writeError(w, r, ge, status, c.requestID, c.traceID, true, a.logger)
				return
			}
			if e.meta.AuthPolicy == PolicyRequirePerm.String() {
				for _, perm := range e.meta.RequiredPerms {
					if !p.HasPerm(perm) {
						writeError(w, r, Forbiddenf("missing required permission %q", perm),
							http.StatusForbidden, c.requestID, c.traceID, false, a.logger)
						return
					}
				}
			}
			// 直接写 Context 字段与 requestState 槽位：免去 WithValue+WithContext 分配，
			// 同时让 Raw 处理器与外层全局中间件均可通过 PrincipalFromContext 读取。
			c.principal = p
			c.hasPrincipal = true
			ctx := r.Context()
			wroteState := false
			if st, ok := ctx.Value(ctxKeyRequestState{}).(*requestState); ok && st != nil && !st.hasPrincipal {
				st.principal = p
				st.hasPrincipal = true
				wroteState = true
			}
			// 若未写入 requestState，或外层/组中间件已通过 ContextWithPrincipal 写入 ctxKeyPrincipal{}，
			// 则必须再包裹一层 ctxKeyPrincipal{} 并同步 c.ctx/c.req，防止下游读到鉴权前的主体。
			// 注：调用过 ContextWithPrincipal 的外层中间件持有的仍是其自身不可变上下文。
			if !wroteState || ctx.Value(ctxKeyPrincipal{}) != nil {
				r = r.WithContext(ContextWithPrincipal(ctx, p))
				c.ctx = r.Context()
				c.req = r
			}
		default:
			writeError(w, r, Forbiddenf("endpoint has no declared auth policy"),
				http.StatusForbidden, c.requestID, c.traceID, false, a.logger)
			return
		}

		// 业务处理与统一编码。
		var (
			resp any
			err  error
		)
		if e.handle != nil {
			resp, err = e.handle(r, c)
		} else if e.raw != nil {
			e.raw.ServeHTTP(w, r)
			return
		} else {
			err = NewError(KindInternal, "", "endpoint has no handler")
		}
		if err != nil {
			ge, status := resolveError(err, a.errorMapper)
			writeError(w, r, ge, status, c.requestID, c.traceID, true, a.logger)
			return
		}
		a.writeSuccess(w, r, resp, e.meta.SuccessStatus, c)
	})
}

// writeSuccess 池化 buffer 先编码后写出，杜绝半截响应（docs/design/01 §2 步骤 10）。
func (a *App) writeSuccess(w http.ResponseWriter, r *http.Request, resp any, status int, c *Context) {
	if resp == nil || status == http.StatusNoContent {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	payload := resp
	if a.envelope {
		payload = map[string]any{"data": resp}
	}
	buf := getResponseBuffer()
	defer putResponseBuffer(buf)
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(payload); err != nil { // Encode 自带尾换行
		writeError(w, r, NewError(KindInternal, "", "response encoding failed").WithCause(err),
			http.StatusInternalServerError, c.requestID, c.traceID, true, a.logger)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodHead {
		// HEAD 只带头部：长度照常声明，禁止写体（RFC 9110 §9.3.2）。
		w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
		w.WriteHeader(status)
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
}

// Handler 返回包好全局中间件链的根处理器（testkit 与自主托管用）。
func (a *App) Handler() http.Handler {
	return a.handler
}

// ServeHTTP 让 App 直接可作为 http.Handler 使用。
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.Handler().ServeHTTP(w, r)
}

// notFoundHandler 是全部模板均未命中时的结构化 404 兜底。
func (a *App) notFoundHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeError(w, r, NotFoundf("no route for %s %s", r.Method, r.URL.Path),
			http.StatusNotFound, requestIDFromContext(r.Context()), traceIDFromRequest(r), false, a.logger)
	})
}

// Endpoints 返回全部业务端点元数据的只读快照。
func (a *App) Endpoints() []EndpointMeta {
	out := make([]EndpointMeta, len(a.endpoints))
	for i, e := range a.endpoints {
		m := e.meta
		m.Tags = slices.Clone(m.Tags)
		m.RequiredPerms = slices.Clone(m.RequiredPerms)
		m.DeclaredErrors = slices.Clone(m.DeclaredErrors)
		m.ReqSchema = cloneSchema(m.ReqSchema)
		m.RespSchema = cloneSchema(m.RespSchema)
		out[i] = m
	}
	return out
}

// Addr 返回配置的监听地址。
func (a *App) Addr() string { return a.addr }

// Ready 报告当前是否接受流量。
func (a *App) Ready() bool { return a.ready.Load() }

// SetReady 手动切换就绪闸门。Run() 在监听建立后自动置 ready 并在停机时下线；
// 该方法供测试工具（testkit）与自定义生命周期编排使用，不与 Run() 并发。
func (a *App) SetReady(v bool) { a.ready.Store(v) }

// StartModules 按序执行模块 OnStart；失败时逆序回滚已启动模块。
func (a *App) StartModules(ctx context.Context) error {
	a.modsMu.Lock()
	defer a.modsMu.Unlock()
	if a.started != 0 {
		return errors.New("core: modules already started")
	}
	for _, m := range a.modules {
		if s, ok := m.(Starter); ok {
			if err := s.OnStart(ctx); err != nil {
				rollback, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.shutdownTimeout)
				defer cancel()
				return errors.Join(fmt.Errorf("core: module %s start failed: %w", m.Name(), err), a.stopModulesLocked(rollback))
			}
			a.logger.Info("module started", "module", m.Name())
		}
		a.started++
	}
	return nil
}

// StopModules 严格逆序执行模块 OnStop；错误经 errors.Join 汇总。
func (a *App) StopModules(ctx context.Context) error {
	a.modsMu.Lock()
	defer a.modsMu.Unlock()
	return a.stopModulesLocked(ctx)
}

func (a *App) stopModulesLocked(ctx context.Context) error {
	var errs []error
	for a.started > 0 {
		a.started--
		m := a.modules[a.started]
		s, ok := m.(Stopper)
		if !ok {
			continue
		}
		if err := s.OnStop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("core: module %s stop failed: %w", m.Name(), err))
		} else {
			a.logger.Info("module stopped", "module", m.Name())
		}
	}
	return errors.Join(errs...)
}

// Run 是进程级入口：启动模块 → 监听 → 等待信号 → 排空 → Shutdown → 逆序停模块。
func (a *App) Run(ctx context.Context) (runErr error) {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := a.StartModules(ctx); err != nil {
		return err
	}
	// 监听失败、服务异常和正常停机共用有界清理路径。
	stopBudget := a.shutdownTimeout
	defer func() {
		stopCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopBudget)
		defer cancel()
		runErr = errors.Join(runErr, a.StopModules(stopCtx))
		if runErr == nil {
			a.logger.Info("shutdown complete")
		}
	}()

	ln, err := net.Listen("tcp", a.addr)
	if err != nil {
		return fmt.Errorf("core: listen on %s: %w", a.addr, err)
	}
	a.logger.Info("listening", "addr", a.addr)

	srv := &http.Server{
		Handler:           a.Handler(),
		ReadHeaderTimeout: a.readHeaderTime,
		ReadTimeout:       a.readTimeout,
		WriteTimeout:      a.writeTimeout,
		IdleTimeout:       a.idleTimeout,
		MaxHeaderBytes:    a.maxHeaderBytes,
	}
	a.ready.Store(true)

	serveErr := make(chan error, 1)
	go func() {
		if serr := srv.Serve(ln); serr != nil && !errors.Is(serr, http.ErrServerClosed) {
			serveErr <- serr
		}
		close(serveErr)
	}()

	select {
	case err := <-serveErr:
		a.ready.Store(false)
		if err != nil {
			return fmt.Errorf("core: server error: %w", err)
		}
		return nil
	case <-ctx.Done():
	}

	// 优雅停机：ready 下线 → drain → Shutdown(60%) → OnStop(剩余)。
	a.ready.Store(false)
	a.logger.Info("shutting down", "drain_delay_ms", a.drainDelay.Milliseconds())
	if a.drainDelay > 0 {
		time.Sleep(a.drainDelay)
	}
	shutdownBudget := a.shutdownTimeout / 5 * 3
	stopBudget -= shutdownBudget
	shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shutdownBudget)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return errors.Join(fmt.Errorf("core: graceful shutdown: %w", err), srv.Close())
	}
	return nil
}

// WithSecuritySchemes 声明本服务真实使用的安全方案，供 /docs/openapi.json 如实输出。
// 类型与凭证位置必须由装配方显式给出；重复名称或非法定义让 NewApp 直接失败。
func WithSecuritySchemes(schemes ...SecurityScheme) Option {
	return func(a *App) error {
		if err := validateSecuritySchemes(schemes); err != nil {
			return err
		}
		a.securitySchemes = append(a.securitySchemes, schemes...)
		return nil
	}
}
