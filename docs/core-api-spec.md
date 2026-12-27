# gGo 核心 API 与模块契约规范（v0.6）

- 对应架构文档：`docs/architecture.md`、`docs/sdd/constitution.md`
- 设计原则：显式优于隐式、构造期失败优于运行期失败、热路径零反射零 `unsafe`、标准库接口一等公民
- 工作区形态：Multi-Module `go.work`（`core` 零外部依赖，`kit` 仅依赖 `core` + 标准库，第三方中间件隔离在 `contrib/*`）

---

## 1. Layer 0：`core/` 微内核 API 规范

`core` 模块仅依赖 Go 1.26+ 标准库，拆分为四个职责清晰的子包：`core/contract`、`core/spi`、`core/host`、`core/httpx`。

### 1.1 契约与错误体系（`core/contract`）

```go
package contract

// ErrorKind 从 1 开始枚举，0 保留为 KindUnknown。
type ErrorKind uint8

const (
	KindUnknown         ErrorKind = iota
	KindInvalidArgument           // 400
	KindUnauthenticated           // 401
	KindForbidden                 // 403
	KindNotFound                  // 404
	KindConflict                  // 409
	KindRateLimited               // 429
	KindInternal                  // 500
	KindUnavailable               // 503
)

func NewError(kind ErrorKind, code, message string) *Error
func ResolveError(err error, mapper ErrorMapper) (*Error, int)

// *Error 为不可变结构化错误，With* 返回浅拷贝，支持 errors.Is / errors.As。
func (e *Error) Kind() ErrorKind
func (e *Error) Code() string
func (e *Error) Message() string
func (e *Error) Hint() string
func (e *Error) Fields() []FieldViolation
func (e *Error) HTTPStatus() int
func (e *Error) Unwrap() error
func (e *Error) WithHint(hint string) *Error
func (e *Error) WithCause(err error) *Error
func (e *Error) WithCode(code string) *Error
func (e *Error) WithViolations(vs ...FieldViolation) *Error

type ErrorSpec struct {
	Status      int
	Code        string
	Description string
}

type FieldViolation struct {
	Field   string `json:"field"`
	Rule    string `json:"rule"`
	Message string `json:"message"`
}

// 身份与鉴权契约
type Principal struct {
	Subject string
	Tenant  string
	Roles   []string
	Perms   map[string]struct{}
}
func (p Principal) HasPerm(perm string) bool
func ContextWithPrincipal(ctx context.Context, p Principal) context.Context
func PrincipalFromContext(ctx context.Context) (Principal, bool)
func ClearPrincipal(ctx context.Context) context.Context

type AuthPolicy uint8
const (
	PolicyUnset AuthPolicy = iota
	PolicyPublic
	PolicyRequireAuth
	PolicyRequirePerm
)

type AuthScheme struct { /* Name, Type, In, ParamName, Scheme, BearerFormat */ }
type AuthVerifier interface {
	Verify(ctx context.Context, r *http.Request) (Principal, error)
}
```

### 1.2 扩展点接口（`core/spi`）

`core/spi` 定义跨传输与中间件扩展的最小接口：
- `TxManager`：`WithinTx(ctx context.Context, fn func(ctx context.Context) error) error`
- `Limiter`：限流判定接口（`kit/resilience` 与 `contrib/resilience/redis` 实现）
- `ConfigSource`：动态配置源接口（`contrib/config/yaml` 与 `contrib/config/nacos` 实现）
- `TraceExtractor`：`func(ctx context.Context) (traceID, spanID string)`
- `ResponseCodec` / `ErrorCodec`：响应与错误序列化扩展点

### 1.3 宿主生命周期（`core/host`）

```go
package host

// TransportRole: RoleEntry (HTTP/gRPC)、RoleWorker (jobs.Pool/消费者)、RoleAdmin (AdminServer)。
func New(opts ...Option) (*Host, error)
// 常用选项：host.WithLogger(l), host.WithTransports(ts...), host.WithHealthRunner(hr)
func (h *Host) Run(ctx context.Context) error
```

`Transport` 实现 `Name()`、`Role()`、`Bind(ctx)`、`Serve(ctx)`、`Drain(ctx)`；`host.Host` 按确定性阶段启动并优雅停机（先摘流与 `Drain` 入口，再排空 Worker，最后关闭基础设施）。

### 1.4 HTTP 传输与泛型路由（`core/httpx`）

```go
package httpx

// 构造器（全部选项返回 error，构造期 fail-closed）
func New(opts ...Option) (*Server, error)
func WithName(v string) Option
func WithAddr(v string) Option
func WithLogger(l *slog.Logger) Option
func WithAuthVerifier(v contract.AuthVerifier) Option
func WithAuthScheme(scheme contract.AuthScheme, v contract.AuthVerifier) Option
func WithMiddleware(mws ...Middleware) Option
func WithPostAuthMiddleware(mws ...Middleware) Option
func WithErrorMapper(m contract.ErrorMapper) Option
func WithErrorCodec(c spi.ErrorCodec) Option
func WithResponseCodec(c spi.ResponseCodec) Option
func WithMaxBodyBytes(n int64) Option
func WithTimeout(d time.Duration) Option
func WithTraceExtractor(fn spi.TraceExtractor) Option

type Middleware func(http.Handler) http.Handler
type Empty struct{}

func (s *Server) Group(prefix string, mws ...Middleware) *Group
func (s *Server) Raw(method, pattern string, h http.Handler, opts ...EndpointOption)
func (s *Server) Build() error
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request)
func (s *Server) Endpoints() []EndpointMeta
func (s *Server) AuthSchemes() []contract.AuthScheme

// 顶层泛型路由注册（Handler 签名固定为 func(context.Context, Req) (Resp, error)）
func Get[Req, Resp any](r Router, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption)
func Post[Req, Resp any](r Router, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption)
func Put[Req, Resp any](r Router, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption)
func Patch[Req, Resp any](r Router, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption)
func Delete[Req, Resp any](r Router, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption)

// 显式鉴权与端点选项（GGO004 强制每个端点声明鉴权策略）
func Public() EndpointOption
func RequireAuth() EndpointOption
func RequirePerm(p string) EndpointOption
func UseAuthScheme(name string) EndpointOption
func SuccessStatus(code int) EndpointOption
func Timeout(d time.Duration) EndpointOption
func Errors(specs ...contract.ErrorSpec) EndpointOption

// 上下文辅助
func RequestIDFromContext(ctx context.Context) string
func TraceIDFromContext(ctx context.Context) string
func RoutePattern(ctx context.Context) string
```

#### 结构体绑定与校验 Tag（启动期预编译，零 `unsafe`、零热路径反射）

| Tag | 来源 | 示例 | 说明 |
| :--- | :--- | :--- | :--- |
| `path` | URL 路径参数 | ``path:"id" validate:"required"`` | 对应 Go 1.22+ `r.PathValue("id")` |
| `query` | URL Query 参数 | ``query:"limit" default:"20"`` | 支持基础类型、切片与 `default` 默认值 |
| `header` | HTTP Header | ``header:"Idempotency-Key" validate:"required"`` | 大小写不敏感匹配 |
| `json` | JSON 请求体 | ``json:"sku" validate:"required,min=1,max=64"`` | 禁止未知字段，受 `MaxBodyBytes` 保护 |
| `validate` | 字段校验 | ``validate:"oneof=all|pending|paid|cancelled"`` | 支持 `required`、`min`、`max`、`oneof` 等 |

错误响应为统一 JSON：`{"error":{"code":"...","message":"...","request_id":"...","trace_id":"..."}}`。成功响应默认直接序列化 `Resp` JSON。

---

## 2. Layer 1：`kit/` 标准件（仅依赖 `core` + 标准库）

| 子包 | 核心 API | 说明 |
| :--- | :--- | :--- |
| `kit/config` | `config.Load[T](opts...)`、`config.Redact(v)`、`config.Dynamic[T]`、`config.Watch[T]` | 选项：`WithEnvPrefix`、`WithFile`、`WithAllowMissingFile`、`WithSource`、`WithValidator`、`WithSecretRoot`。带 `secret:"true"` / `mask:"true"` / `secretfile:"..."` 的字段经 `Redact` 输出 `"***REDACTED***"`。 |
| `kit/obs` | `obs.NewLogger(opts...)`、`obs.NewAdminServer(opts...)` | 结构化 `slog` 日志脱敏与管理面服务（`/healthz`、`/readyz`、`/metrics`）。**注意：Prometheus 指标与隔离 Registry 已迁至 `contrib/obs/prom`。** |
| `kit/resilience` | `NewLocalLimiter(opts...)`、`RateLimit(lim, keyFn)`、`MaxInFlight(limit, retryAfter)`、`NewCircuitBreaker(opts...)`、`Retry(ctx, fn, opts...)`、`OutboundRoundTripper(base, opts...)` | 限流构造：`resilience.NewLocalLimiter(resilience.WithGlobal(rate, burst), resilience.WithKeyLimit(rate, burst), ...)` 返回 `(spi.Limiter, error)`；中间件：`resilience.RateLimit(lim, keyFn)` 返回 `(func(http.Handler) http.Handler, error)`，`keyFn` 为 `nil` 时按全局限流。 |
| `kit/auth` | `NewAPIKeyVerifier`、`NewRBACPolicy` | 零依赖认证授权件；OIDC / JWT / JWKS 已迁至 `contrib/auth/oidc`。 |
| `kit/data` | `data.NewDB(ctx, opts...)`、`data.NewTxManager(data.WithDB(db))` | `NewTxManager` 返回 `(spi.TxManager, error)`；支持嵌套 Savepoint 与 panic 回滚。 |
| `kit/data/sqltx` | `sqltx.Current(txCtx) *sql.Tx`、`sqltx.Executor(txCtx, db) DBTX` | 在 `WithinTx` 回调内按连接池提取事务句柄。 |
| `kit/jobs` | `jobs.NewPool(opts...)`、`Pool.Register`、`Pool.Enqueue`、`Pool.Serve`、`Pool.Drain` | 选项：`WithQueueSize`、`WithConcurrency`、`WithDrainTimeout`、`WithName`、`WithOnError`、`WithRetryBaseDelay`。满队列返回 `jobs.ErrQueueFull`；实现 `host.Transport` (`RoleWorker`)。 |

---

## 3. Layer 1.5：`contrib/*` 生态适配器（按需引入）

第三方依赖隔离在独立子模块中：
- `contrib/obs/prom`（包名 `promobs`）：`promobs.NewMetrics(promobs.WithGoCollectors(false))`、`m.Registry() *prometheus.Registry`、`m.Handler() http.Handler`、`m.Middleware() func(http.Handler) http.Handler`、`m.ObserveRequest(...)`。
- `contrib/obs/otel`：OpenTelemetry Trace / 传播器适配。
- `contrib/auth/oidc`：OIDC / JWT / JWKS（HS256/RS256/ES256）。
- `contrib/config/yaml`、`contrib/config/nacos`：YAML 与 Nacos 动态配置源。
- `contrib/registry/nacos`：Nacos 服务注册与发现。
- `contrib/transport/grpc`、`contrib/data/pgx`、`contrib/broker/nats`、`contrib/resilience/redis`、`contrib/openapi`。

---

## 4. Layer 2：工具链与测试底座

### 4.1 `testkit`（零端口内存 HTTP 测试）

```go
ta := testkit.NewApp(t, module.Routes) // 或 testkit.NewAppWithOptions(t, module.Routes, opts...)
resp := ta.Post("/v1/orders").AsUser("alice", "order:create").
    JSON(map[string]any{"sku": "sku-book", "quantity": 1}).Do()
resp.AssertStatus(201).AssertJSONPath("status", "pending")
resp.AssertErrorCode("ORDER_NOT_OWNED")
resp.Decode(&target) // 裸 JSON；Envelope 模式用 DecodeEnvelope(field, &target)
// resp.Header(), resp.Status(), resp.Body()
// testkit.WithRollbackTx(t, db)
```

### 4.2 静态门禁与 Multi-Module CLI 命令

配置文件为 `ggo.json`（严格 JSON，禁止未知键），统一豁免注释为 `// ggo:allow <RULE_ID> [reason]`，覆盖 `GGO001`–`GGO009`（模块依赖方向、错误单一处理、禁 `init()`/全局可变依赖、路由显式鉴权、Context 断链、外部 HTTP 超时、高基数指标标签、校验型构造器函数选项、热路径零 `unsafe`/反射约束）。

多模块工作区下推荐命令：
- 运行订单示例测试：`cd examples && go test -race ./order`
- 差异门禁：`cd cmd/ggo && go run . check --mode=diff --format=json --root ../../examples`
- 全量审计：`cd cmd/ggo && go run . check --mode=audit --format=json --root ../../examples`
- 路由与依赖图：`cd cmd/ggo && go run . map --root ../../examples`
- 完整本地 CI：`bash scripts/ci_local.sh`
