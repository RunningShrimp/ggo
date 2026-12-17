package core

import (
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"strings"
	"time"
)

// AuthPolicy 是端点声明的显式鉴权策略（docs/architecture.md ADR-004）。
type AuthPolicy uint8

const (
	// PolicyUnset 表示未声明策略；严格模式下 NewApp 拒绝启动并报告注册点 file:line。
	PolicyUnset AuthPolicy = iota
	// PolicyPublic 允许匿名访问。
	PolicyPublic
	// PolicyRequireAuth 要求任意已认证主体。
	PolicyRequireAuth
	// PolicyRequirePerm 要求主体具备全部声明权限。
	PolicyRequirePerm
)

// String 输出策略可读名称（日志与 analyzer 报告用）。
func (p AuthPolicy) String() string {
	switch p {
	case PolicyPublic:
		return "public"
	case PolicyRequireAuth:
		return "require_auth"
	case PolicyRequirePerm:
		return "require_perm"
	default:
		return "unset"
	}
}

// EndpointMeta 描述端点完整元数据：行为、鉴权、文档与源码位置。
// 它是 /docs 端点、analyzer 与 MCP map 工具的统一事实来源。
type EndpointMeta struct {
	Method         string         `json:"method"`
	Pattern        string         `json:"pattern"`
	Summary        string         `json:"summary,omitempty"`
	Description    string         `json:"description,omitempty"`
	Deprecated     string         `json:"deprecated,omitempty"`
	Tags           []string       `json:"tags,omitempty"`
	SuccessStatus  int            `json:"success_status"`
	TimeoutMs      int64          `json:"timeout_ms,omitempty"`
	AuthPolicy     string         `json:"auth_policy"`
	RequiredPerms  []string       `json:"required_perms,omitempty"`
	DeclaredErrors []string       `json:"declared_errors,omitempty"`
	ReqType        string         `json:"req_type,omitempty"`
	RespType       string         `json:"resp_type,omitempty"`
	ReqSchema      map[string]any `json:"req_schema,omitempty"`
	RespSchema     map[string]any `json:"resp_schema,omitempty"`
	SourceFile     string         `json:"source_file,omitempty"`
	SourceLine     int            `json:"source_line,omitempty"`
}

// handleFunc 是类型擦除后的端点处理器：bind/validate/业务调用已在泛型闭包内完成。
type handleFunc func(r *http.Request, c *Context) (any, error)

// endpoint 是运行期端点记录：元数据 + 启动期编译产物。
type endpoint struct {
	meta   EndpointMeta
	plan   *bindPlan // 泛型端点的预编译计划；Raw 端点为 nil
	raw    http.Handler
	handle handleFunc
	mws    []Middleware // 组中间件（在 dispatch 外层执行）
	serve  http.Handler // 注册期预构建的最终处理器：dispatch + 组中间件链

	authScheme string // UseAuthScheme 的显式选择，空值沿用单一校验器
	verifier   AuthVerifier
}

// handleFuncJSONBody 声明该端点需要读 JSON 请求体（由计划推导）。
// 放在 endpoint 上以便 dispatch 统一处理 MaxBytesReader。
func (e *endpoint) wantsJSONBody() bool {
	return e.plan != nil && e.plan.hasJSONBody
}

// Router 持有注册表引用与组级前缀/中间件。
// 注册只发生在 Module.Routes 执行期间（启动期），此后 Endpoints() 运行期只读。
type Router struct {
	app      *App
	prefix   string
	groupMws []Middleware
}

// Group 返回挂载于 prefix、附加中间件的子路由组。
// 组中间件在全局中间件之后、Auth Gate 之前执行（docs/design/01 §2）。
func (r *Router) Group(prefix string, mws ...Middleware) *Router {
	g := &Router{app: r.app, prefix: joinPattern(r.prefix, prefix)}
	g.groupMws = append(g.groupMws, append(slices.Clone(r.groupMws), mws...)...)
	return g
}

// joinPattern 规范拼接组前缀与端点路径。
func joinPattern(prefix, path string) string {
	if prefix == "" || prefix == "/" {
		return normalizePatternPath(path)
	}
	if path == "" || path == "/" {
		return normalizePatternPath(prefix)
	}
	return normalizePatternPath(prefix) + "/" + strings.Trim(path, "/")
}

// normalizePatternPath 保证以 / 开头、无尾斜杠（根路径除外）。
func normalizePatternPath(p string) string {
	p = "/" + strings.Trim(p, "/")
	if p != "/" {
		p = strings.TrimSuffix(p, "/")
	}
	return p
}

// routeApplier 是 EndpointOption 的内部应用接口。
type routeApplier func(*endpoint) error

// EndpointOption 是泛型端点的注册期选项。
type EndpointOption struct {
	route routeApplier
}

// Public 将端点声明为允许匿名访问。
func Public() EndpointOption {
	return EndpointOption{route: func(e *endpoint) error {
		e.meta.AuthPolicy = PolicyPublic.String()
		return nil
	}}
}

// RequireAuth 声明端点要求任意已认证主体。
func RequireAuth() EndpointOption {
	return EndpointOption{route: func(e *endpoint) error {
		e.meta.AuthPolicy = PolicyRequireAuth.String()
		return nil
	}}
}

// RequirePerm 声明端点要求主体具备全部给定权限。
func RequirePerm(perms ...string) EndpointOption {
	return EndpointOption{route: func(e *endpoint) error {
		if len(perms) == 0 {
			return fmt.Errorf("RequirePerm requires at least one permission")
		}
		e.meta.AuthPolicy = PolicyRequirePerm.String()
		e.meta.RequiredPerms = append(e.meta.RequiredPerms, perms...)
		return nil
	}}
}

// Summary 设置 OpenAPI summary。
func Summary(s string) EndpointOption {
	return EndpointOption{route: func(e *endpoint) error { e.meta.Summary = s; return nil }}
}

// Description 设置 OpenAPI description。
func Description(s string) EndpointOption {
	return EndpointOption{route: func(e *endpoint) error { e.meta.Description = s; return nil }}
}

// Deprecated 标记端点废弃并说明原因。
func Deprecated(reason string) EndpointOption {
	return EndpointOption{route: func(e *endpoint) error { e.meta.Deprecated = reason; return nil }}
}

// Tags 附加 OpenAPI tags。
func Tags(tags ...string) EndpointOption {
	return EndpointOption{route: func(e *endpoint) error { e.meta.Tags = append(e.meta.Tags, tags...); return nil }}
}

// StatusCode 覆盖成功响应码（默认 200；Resp 为 Empty 时 204）。
func StatusCode(code int) EndpointOption {
	return EndpointOption{route: func(e *endpoint) error {
		if code < 200 || code > 299 {
			return fmt.Errorf("StatusCode %d outside 2xx range", code)
		}
		e.meta.SuccessStatus = code
		return nil
	}}
}

// Timeout 为单端点设置处理超时。
func Timeout(d time.Duration) EndpointOption {
	return EndpointOption{route: func(e *endpoint) error {
		if d <= 0 {
			return fmt.Errorf("Timeout requires a positive duration")
		}
		e.meta.TimeoutMs = d.Milliseconds()
		return nil
	}}
}

// Errors 声明端点契约内的稳定错误码集合。
func Errors(codes ...string) EndpointOption {
	return EndpointOption{route: func(e *endpoint) error {
		e.meta.DeclaredErrors = append(e.meta.DeclaredErrors, codes...)
		return nil
	}}
}

// callerLocation 捕获跳过 core 内部帧后的第一个用户注册调用点。
// core 目录下的 _test.go 注册点（testkit/fnModule 场景）视为用户代码；
// testing 框架帧一律跳过。
func callerLocation() (string, int) {
	pcs := make([]uintptr, 10)
	n := runtime.Callers(4, pcs)
	frames := runtime.CallersFrames(pcs[:n])
	for {
		f, more := frames.Next()
		file := f.File
		isCoreTest := strings.HasSuffix(file, "_test.go") && strings.Contains(file, "/core/")
		if isCoreTest {
			return file, f.Line
		}
		if !strings.Contains(file, "/core/") && !strings.Contains(file, "/src/testing/") {
			return file, f.Line
		}
		if !more {
			break
		}
	}
	return "", 0
}

// Get 注册 GET 端点。
func Get[Req, Resp any](r *Router, pattern string, h Handler[Req, Resp], opts ...EndpointOption) {
	compileAndRegister(r, http.MethodGet, pattern, h, opts)
}

// Post 注册 POST 端点。
func Post[Req, Resp any](r *Router, pattern string, h Handler[Req, Resp], opts ...EndpointOption) {
	compileAndRegister(r, http.MethodPost, pattern, h, opts)
}

// Put 注册 PUT 端点。
func Put[Req, Resp any](r *Router, pattern string, h Handler[Req, Resp], opts ...EndpointOption) {
	compileAndRegister(r, http.MethodPut, pattern, h, opts)
}

// Patch 注册 PATCH 端点。
func Patch[Req, Resp any](r *Router, pattern string, h Handler[Req, Resp], opts ...EndpointOption) {
	compileAndRegister(r, http.MethodPatch, pattern, h, opts)
}

// Delete 注册 DELETE 端点。
func Delete[Req, Resp any](r *Router, pattern string, h Handler[Req, Resp], opts ...EndpointOption) {
	compileAndRegister(r, http.MethodDelete, pattern, h, opts)
}

// Raw 注册绕过绑定/校验流水线的原始 http.Handler 端点（鉴权与文档元数据仍然生效）。
func Raw(r *Router, method, pattern string, h http.Handler, opts ...EndpointOption) {
	r.register(method, pattern, h, nil, nil, opts)
}

// Handler 是 gGo 泛型业务处理器：req 已完成绑定与校验。
type Handler[Req, Resp any] func(c *Context, req *Req) (*Resp, error)

// Empty 表示无请求体/无响应体的占位类型；Resp 为 Empty 时默认返回 204。
type Empty struct{}

// pathMatch 对 pattern 与 path 做分段匹配（已 clean 的路径）。
// 支持 {name} 单段、{name...} 尾段通配、{$} 精确尾斜杠。
func pathMatch(pattern, path string) bool {
	pp := splitSegments(pattern)
	sp := splitSegments(path)
	if len(pp) == 0 && len(sp) == 0 {
		return true
	}
	for i, seg := range pp {
		if i >= len(sp) {
			return false
		}
		switch {
		case seg == "{$}":
			return i == len(sp)-1 && sp[i] == ""
		case strings.HasSuffix(seg, "...}"): // {name...} 尾段通配（含收尾大括号）
			return i == len(pp)-1
		case strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}"):
			continue
		case seg != sp[i]:
			return false
		}
	}
	return len(pp) == len(sp)
}

// allowedMethods 返回与该路径模板相同路径部分的全部端点方法（405 Allow 头）。
func allowedMethods(eps []*endpoint, path string) []string {
	var out []string
	for _, e := range eps {
		_, p := splitMethodPattern(e.meta.Pattern)
		if pathMatch(p, path) {
			out = append(out, e.meta.Method)
		}
	}
	if len(out) > 1 {
		slices.Sort(out)
	}
	return out
}

// splitMethodPattern 把 "POST /v1/orders/{id}" 拆为方法与路径。
func splitMethodPattern(pattern string) (method, path string) {
	m, p, found := strings.Cut(pattern, " ")
	if !found {
		return "", pattern
	}
	return m, p
}

// splitSegments 去除首斜杠后按 / 切段；空段丢弃，但保留尾斜杠产生的空段
// （/{$} 精确尾斜杠匹配依赖它，如 "/v1/" → ["v1", ""]）。
func splitSegments(p string) []string {
	p = strings.TrimLeft(p, "/")
	trailing := strings.HasSuffix(p, "/")
	p = strings.TrimRight(p, "/")
	if p == "" && !trailing {
		return nil
	}
	parts := strings.Split(p, "/")
	out := make([]string, 0, len(parts)+1)
	for _, s := range parts {
		if s != "" {
			out = append(out, s)
		}
	}
	if trailing {
		out = append(out, "")
	}
	return out
}
