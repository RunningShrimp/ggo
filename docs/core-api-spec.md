# gGo 核心 API 与模块契约规范

- 本文包含设计目标。现有实现与未交付项见[工程审查](architecture-review-v0.4.md)。
- 对应架构文档：`docs/architecture.md`
- 设计原则：显式优于隐式、构造期失败优于运行期失败、热路径零反射、标准库接口一等公民

---

## 1. Layer 0：`core` 微内核 API 规范

`core` 包仅依赖 Go 标准库，提供最小完备的应用骨架。

### 1.1 应用实例与生命周期（`App` & `Module`）

```go
package core

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

// Option 遵循“构造期返回 error”原则，禁止把非法配置拖延到运行期。
type Option func(*App) error

// Module 是业务域与基础设施接入 gGo 的唯一标准扩展单元。
type Module interface {
	Name() string
	Routes(r *Router)
}

// Starter 是可选生命周期钩子：需要启动后台资源（连接池、消费者等）的模块实现。
type Starter interface {
	OnStart(ctx context.Context) error
}

// Stopper 是可选生命周期钩子：优雅停机时按注册逆序调用。
type Stopper interface {
	OnStop(ctx context.Context) error
}

// HealthChecker 是可选健康探针接口：接入 /readyz 聚合检查。
type HealthChecker interface {
	Health(ctx context.Context) error
}

func NewApp(opts ...Option) (*App, error)

// 核心内置 Option（全部做合法性校验）
func WithAddr(addr string) Option
func WithLogger(logger *slog.Logger) Option
func WithShutdownTimeout(d time.Duration) Option
func WithServerTimeouts(readHeader, read, write, idle time.Duration) Option
func WithMaxBodyBytes(n int64) Option
func WithModules(mods ...Module) Option
func WithMiddleware(mws ...Middleware) Option
func WithErrorMapper(mapper ErrorMapper) Option
func WithAuthVerifier(v AuthVerifier) Option
func WithSecuritySchemes(schemes ...SecurityScheme) Option
func WithAuthScheme(s SecurityScheme, v AuthVerifier) Option

// 暴露标准 http.Handler，便于直接嵌入 net/http、httptest 与 testkit。
func (a *App) Handler() http.Handler

// 阻塞启动 HTTP 服务，自动监听 SIGINT/SIGTERM 并执行确定性优雅停机。
func (a *App) Run(ctx context.Context) error

// 返回所有已注册端点的不可变契约元数据，供 OpenAPI / llms.txt / MCP 使用。
func (a *App) Endpoints() []EndpointMeta
```

生命周期确定性顺序：
1. `NewApp` 校验所有 Option 与模块重名冲突，构建 `Router` 并预编译所有端点的绑定/校验计划；若存在非法 Tag、缺失鉴权策略（严格模式）或路由冲突，直接返回 `error`。
2. `Run` 按模块注册顺序依次执行 `Starter.OnStart(ctx)`（此时 HTTP 尚未监听，仅实现 `Stopper` 的模块也参与后续清理）；任意模块启动失败则立即逆序回滚已启动模块的 `OnStop` 并返回聚合错误（`errors.Join`）。
3. 收到退出信号后：`/readyz` 置为不可用（503）→ 调用 `http.Server.Shutdown(ctx)` 排空在途请求 → 逆序执行 `Stopper.OnStop(ctx)` → 返回合并后的收尾错误。启动上下文随停止信号取消，在途请求需处理工作池拒绝新任务的情况。

### 1.2 泛型契约路由与元数据（`Router` & `Handler`）

```go
package core

import "net/http"

// Handler 是强类型业务处理函数，杜绝手写 ShouldBind / c.JSON 样板。
// Req 必须为结构体指针（或 Empty 表示无入参），Resp 为任意可序列化结构体指针或 Empty。
type Handler[Req any, Resp any] func(ctx *Context, req *Req) (*Resp, error)

// Empty 表示显式无入参或无响应体（如 204 No Content）。
type Empty struct{}

// 顶层泛型注册函数（Go 方法不支持新增类型参数，采用包级泛型函数最符合 Idiomatic Go）。
func Get[Req, Resp any](r *Router, pattern string, h Handler[Req, Resp], opts ...EndpointOption)
func Post[Req, Resp any](r *Router, pattern string, h Handler[Req, Resp], opts ...EndpointOption)
func Put[Req, Resp any](r *Router, pattern string, h Handler[Req, Resp], opts ...EndpointOption)
func Patch[Req, Resp any](r *Router, pattern string, h Handler[Req, Resp], opts ...EndpointOption)
func Delete[Req, Resp any](r *Router, pattern string, h Handler[Req, Resp], opts ...EndpointOption)

// 挂载标准 http.Handler。默认响应包装器未透传 Flush 和 Hijack，不能据此假定支持 SSE 或 WebSocket。
func Raw(r *Router, method, pattern string, h http.Handler, opts ...EndpointOption)

// 分组与局部中间件（继承父级前缀与中间件，绝不篡改父级状态）。
func (r *Router) Group(prefix string, mws ...Middleware) *Router

// EndpointOption 显式声明接口元数据与安全策略（SSOT）。
type EndpointOption func(*EndpointMeta)

func Public() EndpointOption                        // 显式声明免鉴权
func RequireAuth() EndpointOption                   // 要求已登录身份
func UseAuthScheme(name string) EndpointOption      // 选择一个已注册的命名方案
func RequirePerm(perms ...string) EndpointOption    // 要求具备指定权限标识
func Summary(text string) EndpointOption            // 接口简述（进入 OpenAPI & llms.txt）
func Description(text string) EndpointOption        // 详细说明
func Deprecated(reason string) EndpointOption       // 废弃声明
func StatusCode(code int) EndpointOption            // 自定义成功状态码（如 201 / 202）
func Timeout(d time.Duration) EndpointOption        // 端点级超时覆盖
func Tags(tags ...string) EndpointOption            // 业务域标签
func Errors(codes ...string) EndpointOption         // 声明该端点可能返回的业务错误码清单
```

#### 多种凭证共用一个 App

单一校验器继续使用 `WithAuthVerifier` 和 `WithSecuritySchemes`。旧模式下，受保护端点缺少方案或无法确定唯一方案时，OpenAPI 仍返回 503。

需要按端点选择校验器时，在 `NewApp` 中为每种凭证传入一个 `WithAuthScheme`。例如以下两项分别绑定会话和任务凭证。

```go
core.WithAuthScheme(core.SecurityScheme{Name: "Session", Type: "apiKey", In: "cookie", ParamName: "sid"}, sessionVerifier)
core.WithAuthScheme(core.SecurityScheme{Name: "Job", Type: "apiKey", In: "header", ParamName: "X-Job-Key"}, jobVerifier)

// 在 Module.Routes 中声明端点
core.Get(r, "/profile", profile, core.RequireAuth(), core.UseAuthScheme("Session"))
core.Post(r, "/jobs", start, core.RequirePerm("jobs:start"), core.UseAuthScheme("Job"))
core.Get(r, "/info", info, core.Public())
```

- 命名模式只接受 `apiKey` 和 `http`。注册名区分大小写，采用 OpenAPI 组件名字符集。校验器负责读取并验证所声明的凭证。
- 每个受保护端点显式选择一项，只有一项时也需选择。禁止与旧选项混用。选择缺失、未知、重复，策略冲突或匿名端点指定方案，均在 `NewApp` 失败。
- 路由注册时绑定校验器。泛型与 Raw 端点都只执行指定校验器，失败立即返回。`RequirePerm` 继续检查主体权限。OpenAPI 逐端点输出对应方案，匿名端点输出空列表。
- 测试时可用 `core.NewApp` 与 `httptest`。现有 `testkit.NewAppWithOptions` 默认注入旧模式的测试校验器。

### 1.3 请求上下文（`Context`）

`core.Context` 保持极简，仅封装标准库请求能力与身份/追踪快捷入口，由 `sync.Pool` 复用并在请求结束时清空引用防止内存泄漏：

```go
package core

import (
	"context"
	"net/http"
)

type Context struct {
	// 非导出字段，避免外部直接篡改底层状态
}

func (c *Context) Context() context.Context       // 获取贯穿全链路的 context.Context
func (c *Context) Request() *http.Request         // 原始请求（只读访问）
func (c *Context) ResponseHeader() http.Header    // 设置自定义响应头
func (c *Context) RequestID() string              // 当前请求唯一 ID
func (c *Context) TraceID() string                // 当前 OTel TraceID（若有）
func (c *Context) Principal() (Principal, bool)   // 当前已认证主体（用户/服务身份与权限）
func (c *Context) PathValue(name string) string   // 透传 Go 1.22+ r.PathValue
```

### 1.4 结构体绑定与启动期预编译校验

请求结构体通过统一 Tag 声明数据来源与校验规则，实现**单一事实来源**：

| Tag | 来源 | 示例 | 说明 |
| :--- | :--- | :--- | :--- |
| `path` | URL 路径参数 | `path:"id" validate:"required,uuid"` | 对应 Go 1.22+ `r.PathValue("id")` |
| `query` | URL Query 参数 | `query:"page" default:"1" validate:"gte=1,lte=1000"` | 支持基础类型、切片与默认值 |
| `header` | HTTP Header | `header:"Idempotency-Key" validate:"required"` | 大小写不敏感匹配 |
| `json` | JSON Request Body | `json:"sku" validate:"required,min=3,max=64"` | 默认禁止未知字段（可按需放宽）并受 `MaxBodyBytes` 保护 |

**零反射热路径实现策略**：
- 注册 `Post[Req, Resp]` 时，在启动期一次性解析 `reflect.TypeOf((*Req)(nil)).Elem()`，生成不可变的 `bindPlan`（包含字段偏移量 `uintptr` / 预编译解析函数切片、预编译正则与校验器列表）以及 OpenAPI JSON Schema。
- 请求到达时，仅执行 `bindPlan` 里的闭包/偏移写入，不在每次请求中重新遍历结构体 Tag 或编译正则。

### 1.5 结构化错误体系与统一响应契约

遵循“单次处理原则”与“绝不向客户端暴露内部技术堆栈”：

```go
package core

// Kind 使用从 1 开始的枚举，0 保留为 KindUnknown。
type ErrorKind uint8

const (
	KindUnknown ErrorKind = iota
	KindInvalidArgument // 400
	KindUnauthenticated // 401
	KindForbidden       // 403
	KindNotFound        // 404
	KindConflict        // 409
	KindRateLimited     // 429
	KindInternal        // 500
	KindUnavailable     // 503
)

type FieldViolation struct {
	Field   string `json:"field"`
	Rule    string `json:"rule"`
	Message string `json:"message"`
}

type Error struct {
	Kind    ErrorKind        // 映射到标准 HTTP Status
	Code    string           // 稳定、机器可读的业务错误码，如 "ORDER_INSUFFICIENT_STOCK"
	Message string           // 安全可外显的错误描述
	Hint    string           // 可选：面向调用方/Agent 的可操作修复指引
	Fields  []FieldViolation // 字段级参数校验失败明细
	Cause   error            // 内部根因（仅写内部日志，绝不序列化到外部响应）
}

func (e *Error) Error() string
func (e *Error) Unwrap() error // 完整支持 errors.Is / errors.As / errors.AsType
```

标准 JSON 错误响应格式（兼容 RFC 9457 语义，结构精简稳定）：

```json
{
  "error": {
    "code": "VALIDATION_FAILED",
    "message": "request validation failed",
    "hint": "ensure qty is between 1 and 100",
    "fields": [
      { "field": "qty", "rule": "gt=0", "message": "must be greater than 0" }
    ],
    "request_id": "req_01J9X...",
    "trace_id": "4bf92f3577b34da6a3ce929d0e0e4736"
  }
}
```

成功响应约定：直接序列化 `*Resp`（或统一采用无冗余嵌套的契约 JSON，避免多层 `{"code":0,"data":...}` 破坏 OpenAPI/SDK 类型推导；若企业规范要求信封格式，通过 `WithResponseEnvelope` 全局选项显式启用）。

---

## 2. Layer 1：`kit` 企业标准件契约

每个 `kit/*` 子包独立设计，严守有界资源、可测试、低基数与安全默认原则。

| 子包 | 核心接口 / 能力 | 关键企业级约束 |
| :--- | :--- | :--- |
| `kit/config` | `Load[T any](opts ...Option) (*T, error)` | 支持 YAML + 环境变量前缀覆盖 + 启动期 Struct 校验；带 `secret:"true"` 标签的字段在导出/打印时自动掩码 |
| `kit/obs` | `NewTelemetry(cfg) (*Telemetry, error)`、`Middleware()` | 默认 `log/slog` JSON 输出；自动注入 `trace_id`/`span_id`；HTTP 指标强制使用 Prometheus Histogram + 路由模板低基数标签 + Trace Exemplar；`pprof` 仅在环境变量显式开启且绑定管理端口时启用 |
| `kit/resilience` | `Recover()`、`Timeout(d)`、`RateLimit(cfg)`、`CircuitBreaker(cfg)`、`MaxInFlight(n)` | 任何重试必须检查 `ctx.Err()` 并使用指数退避+抖动；所有限流器/断路器并发安全且状态可指标化 |
| `kit/auth` | `JWTVerifier`、`APIKeyVerifier`、`RBACPolicy` | 与 `core.AuthVerifier` 对接；默认拒绝（Deny-by-Default）：若开启严格模式，未显式标注 `Public()`/`RequireAuth()`/`RequirePerm()` 的路由禁止启动 |
| `kit/data` | `TxManager` 接口（`WithinTx(ctx, fn)`）+ `sqlc`/`GORM` 适配 | 事务句柄通过私有 Context Key 透明传递，支持嵌套事务（Savepoint 或复用外层事务）；强制校验连接池 `MaxOpenConns`、`MaxIdleConns`、`ConnMaxLifetime` 有界设置 |
| `kit/jobs` | `Scheduler` / `Queue` 抽象 + 内存/Redis 驱动 | 任务执行强制绑定超时 `context`、幂等键、最大重试次数与死信回调；遵循 `Module` 优雅停机排空在途任务 |

---

## 3. 企业应用标准目录模板（垂直切片）

基于 `gGo` 构建的企业应用统一采用 **Feature-First 垂直切片结构**：

```text
my-enterprise-service/
├── AGENTS.md                   # <3000 字符：仓库导航、硬性规则与 ggo check 命令
├── llms.txt                    # 自动生成：全服务路由、错误码与模块契约摘要
├── cmd/
│   └── server/
│       └── main.go             # 极薄入口：Load Config -> Wire Platform -> Register Modules -> app.Run
├── internal/
│   ├── platform/               # 基础设施初始化（DB、Redis、OTel、AuthVerifier）
│   └── modules/                # 按业务领域垂直切片
│       ├── order/
│       │   ├── contract.go     # 对外唯一边界：Req/Resp DTO、跨模块调用 Port 接口、业务错误码
│       │   ├── module.go       # Module 实现：构造函数、Routes 注册、OnStart/OnStop
│       │   ├── service.go      # 纯领域逻辑（零 net/http 依赖，面向接口编程）
│       │   ├── repo.go         # 数据访问实现（sqlc / GORM / database/sql）
│       │   └── order_test.go   # 内存端到端行为、权限与并发测试
│       └── inventory/
│           └── ...
├── migrations/                 # 数据库迁移脚本
└── ggo.yaml                    # 架构边界规则、基线文件与门禁配置
```

依赖约定如下。GGO001 检查模块间包导入，装配根由代码评审确认。
- `internal/modules/order` 如需调用 `inventory`，**只能**导入 `inventory` 的公开契约接口（如 `inventory/contract` 子包，单独命名一个 `contract.go` 文件不能隔离包依赖），严禁直接导入其内部 `repo` 或未导出实现。
- `cmd/server/main.go` 是唯一的装配根（Composition Root），负责将具体实现注入各模块构造函数。

---

## 4. 性能预算与基准门禁

以仓内 `core/bench_test.go` 和 H028 修订预算衡量框架核心层。

| 基准场景 | 目标延迟预算 | 目标内存分配 | 守护策略 |
| :--- | :--- | :--- | :--- |
| 静态路由 + 空入参/小 JSON 响应 | `< 800 ns/op` | `<= 3 allocs/op` | 复用 `Context` 与编码缓冲，零热路径反射 |
| 路径参数 + Query + JSON 绑定与校验 | `< 2.5 µs/op` | `<= 11 allocs/op` | 启动期预编译 `bindPlan` 与正则 |
| 默认 Handler 链（Recover、RequestID、MaxBody、AccessLog、模拟认证） | `< 5 µs/op` | `<= 18 allocs/op` | 日志强制 `slog.LogAttrs`，避免接口装箱 |
| 本地发布比较 | 各项中位耗时增幅 `< 10%` | B/op 与 allocs/op 中位数均不增长 | 同机串行运行 `go test -bench=. -benchmem -count=6 ./core/...`，用 `benchstat` 检查波动 |

前两项直接调用端点。第三项未安装 OTel 导出器。CI 的基准工作流只报告数据，发布前另用 `python3 scripts/check_perf.py base.txt candidate.txt` 对照同机同工具链样本。
