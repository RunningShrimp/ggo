# SDD 规格 01：微内核 `core/`（`host` / `contract` / `spi` / `httpx`）

本规格定义 gGo v0.5 Layer 0 微内核的精确包结构、接口签名、状态机与验收断言。遵守 [架构宪法](constitution.md)（特别是 P1 零外部依赖、P3 返回 `error` 的选项、P6 零不安全强转、P7 有界并发、P8 Fail-Closed、经 Ruling S1-9 修订总 LOC ≤ 2,800）。

---

## 1. 包拆分职责（终结 731 行 `App` 上帝对象）

| 子包 | 单一职责 | 内部允许依赖 |
|---|---|---|
| `core/contract` | 传输无关契约：不可变 `Error`、`ErrorKind`、`ErrorSpec`、`Principal`、`AuthPolicy`、`AuthVerifier` | stdlib |
| `core/spi` | 纯标准库端口接口：`ConfigSource`、`Registry`、`Discovery`、`TxManager`、`Limiter`、`Publisher`、`Subscriber`、`TraceExtractor`、`ResponseCodec`、`ErrorCodec` | stdlib + `core/contract` |
| `core/host` | 6 阶段进程生命周期内核：`Host`、`Component`、`Transport`、`HealthRunner`、信号与共享截止时间停机 | stdlib + `core/contract` + `core/spi` |
| `core/httpx` | 标准 `net/http` 传输适配：Go 1.22 原生路由、固定顺序中间件链、零 `unsafe` 启动期编译绑定校验、流式与 multipart | stdlib + `core/contract` + `core/spi` + `core/host` |

---

## 2. `core/contract` 规格（`REQ-CORE-001` – `REQ-CORE-007`）

- **`REQ-CORE-001`（不可变结构化错误）**：`Error` 所有字段私有或只读语义，任意 `WithHint`、`WithCause`、`WithViolations`、`WithCode` 均必须返回浅拷贝新实例，**绝不原地修改接收者**，以消除并发修改包级哨兵错误的竞态。
- **`REQ-CORE-002`（单一映射表 `kindMeta`）**：使用一个 `[9]kindMeta` 表统一定义 `ErrorKind`（`KindUnknown = 0` 起）的 `HTTPStatus`、`GRPCCode`、`DefaultCode`、`LogLevel` 与 `Public` 属性，取代原有 4 个平行 `switch`。
- **`REQ-CORE-003`（`ResolveError` 严格优先级与防泄露）**：
  1. 优先匹配 `errors.As(err, &ce)`（`*contract.Error`），避免包装过的下游超时被通用 `504`/`499` 覆盖；
  2. 其次匹配自定义 `ErrorMapper`；
  3. 其次 `context.DeadlineExceeded` → `504 GATEWAY_TIMEOUT`、`context.Canceled` → `499 REQUEST_CANCELED`（日志级别必为 `slog.LevelInfo`，禁止触发 Error 报警）；
  4. 其余未知错误或 `KindInternal` 一律对外返回固定安全文案 `"internal server error"`，绝不外泄 `Message` 或 `Cause`。
- **`REQ-CORE-004`（结构化 `ErrorSpec`）**：替代原有纯字符串 `Errors(codes ...string)`，显式记录 `Status int`、`Code string`、`Description string`，供 OpenAPI 与 `delta` 准确表达 403/404/409/429。
- **`REQ-CORE-005`（`Principal` 上下文注入）**：提供 `ContextWithPrincipal(ctx, p)` 与 `PrincipalFromContext(ctx) (Principal, bool)`；对外返回的 `Roles`、`Perms`、`Claims` 必须为只读或克隆视图，防止单次请求篡改共享缓存主体。
- **`REQ-CORE-006`（`AuthPolicy` 枚举从 1 开始）**：`PolicyUnset = 0`、`PolicyPublic`、`PolicyRequireAuth`、`PolicyRequirePerm`。
- **`REQ-CORE-007`（校验型构造器约束）**：`AuthScheme` 与 `AuthVerifier` 注册统一拒绝 `nil` 或带类型 nil（typed-nil），且跨多个 `WithAuthScheme` 调用检测重名冲突。

```go
package contract

type ErrorKind uint8

const (
	KindUnknown ErrorKind = iota
	KindInvalidArgument
	KindUnauthenticated
	KindForbidden
	KindNotFound
	KindConflict
	KindRateLimited
	KindInternal
	KindUnavailable
)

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

func NewError(kind ErrorKind, code, message string) *Error
func (e *Error) WithHint(hint string) *Error
func (e *Error) WithCause(err error) *Error
func (e *Error) WithViolations(vs ...FieldViolation) *Error
func (e *Error) Kind() ErrorKind
func (e *Error) Code() string
func (e *Error) Message() string
func (e *Error) Hint() string
func (e *Error) Fields() []FieldViolation
func (e *Error) Unwrap() error
func ResolveError(err error, mapper ErrorMapper) (*Error, int)

func ContextWithPrincipal(ctx context.Context, p Principal) context.Context
func PrincipalFromContext(ctx context.Context) (Principal, bool)
```

---

## 3. `core/spi` 规格（`REQ-CORE-008` – `REQ-CORE-013`）

- **`REQ-CORE-008`（`ConfigSource`）**：抽象静态与动态配置源，支持原子热更新事件流。
- **`REQ-CORE-009`（`Registry` & `Discovery`）**：`ServiceInstance` 原生包含 `Namespace`、`Group`、`Cluster`、`Weight`、`Ephemeral` 与 `Metadata`，直接对齐 Nacos / Spring Cloud Alibaba、Consul 与 K8s。
- **`REQ-CORE-010`（`TxManager`）**：统一事务边界与 `TxOption`（`WithIsolation`、`WithReadOnly`、`WithSavepoint`），供 `kit/data` 与 `contrib/data/{pgx,gorm}` 实现。
- **`REQ-CORE-011`（`Limiter`）**：统一进程内与分布式（Redis GCRA）限流判定契约。
- **`REQ-CORE-012`（`Publisher` / `Subscriber` / `Message`）**：统一字节载荷（`[]byte`）、幂等键（`IdempotencyKey`）与追踪头传播，供 `contrib/broker/*` 实现。
- **`REQ-CORE-013`（`TraceExtractor`、`ResponseCodec`、`ErrorCodec`）**：打通日志/指标与 OTel Trace 的解耦注入，以及默认 REST / `{"data":...}` / 企业自定义信封的可插拔编解码。

```go
package spi

type ConfigFormat uint8

const (
	FormatUnknown ConfigFormat = iota
	FormatJSON
	FormatYAML
	FormatTOML
)

type ConfigEvent struct {
	Data    []byte
	Format  ConfigFormat
	Version string
}

type ConfigSource interface {
	Name() string
	Load(ctx context.Context) (ConfigEvent, error)
	Watch(ctx context.Context) (<-chan ConfigEvent, error) // 静态源返回 nil, nil
}

type ServiceInstance struct {
	ID        string
	Name      string
	Namespace string
	Group     string
	Cluster   string
	Version   string
	Endpoints []string // 如 "http://10.0.0.1:8080", "grpc://10.0.0.1:9090"
	Weight    float64
	Ephemeral bool
	Metadata  map[string]string
}

type Registry interface {
	Register(ctx context.Context, inst ServiceInstance) error
	Deregister(ctx context.Context, inst ServiceInstance) error
}

type Watcher interface {
	Next() ([]ServiceInstance, error)
	Stop() error
}

type Discovery interface {
	Instances(ctx context.Context, service string) ([]ServiceInstance, error)
	Watch(ctx context.Context, service string) (Watcher, error)
}

type TxOption func(*TxOptions) error

type TxOptions struct {
	Isolation sql.IsolationLevel
	ReadOnly  bool
	Savepoint bool
}

type TxManager interface {
	WithinTx(ctx context.Context, fn func(ctx context.Context) error, opts ...TxOption) error
}

type Limiter interface {
	Allow(ctx context.Context, key string) (allowed bool, retryAfter time.Duration, err error)
}

type Message struct {
	Topic          string
	Key            string
	IdempotencyKey string
	Headers        map[string]string
	Payload        []byte
}

type Publisher interface {
	Publish(ctx context.Context, msg Message) error
}

type Subscriber interface {
	Subscribe(ctx context.Context, topic string, fn func(ctx context.Context, msg Message) error) error
}

type TraceExtractor func(ctx context.Context) (traceID, spanID string)

type ResponseCodec interface {
	Encode(w http.ResponseWriter, r *http.Request, status int, payload any) error
}

type ErrorCodec interface {
	EncodeError(w http.ResponseWriter, r *http.Request, err *contract.Error, status int, reqID, traceID string) error
}
```

---

## 4. `core/host` 6 阶段生命周期内核与统一探针（`REQ-CORE-014` – `REQ-CORE-019`）

- **`REQ-CORE-014`（彻底解耦 `Component` 与 `Transport`）**：DB 连接池、Redis、OTel Exporter、Nacos Client、企业内部 SDK 只实现 `Component`（无空 `Routes()` 方法）；HTTP API、`AdminServer`、gRPC Server、MQ Consumer、Jobs Worker 实现 `Transport`（区分 `RoleEntry` 入口服务与 `RoleWorker` 后台工作服务）。
- **`REQ-CORE-015`（确定性 6 阶段状态机）**：`Host.Run(ctx)` 严格按下方顺序推进，任何启动失败逆序回滚已完成阶段并经 `errors.Join` 汇总返回。
- **`REQ-CORE-016`（`compCtx` 与 SIGTERM 解耦）**：`Component.OnStart` 与 `Transport.Serve` 接收独立的 `compCtx`，**不得**在 SIGTERM 到达第 0ms 立即取消；必须等全部 `RoleEntry` 排空完成后才排空 `RoleWorker`，最后才取消 `compCtx` 并逆序 `OnStop`。
- **`REQ-CORE-017`（共享停机截止时间与二次信号）**：收到 `SIGINT`/`SIGTERM` 时计算唯一 `deadline := time.Now().Add(shutdownTimeout)`；`DrainDelay` 期间通过 `select` 监听二次信号并扣减总预算（不再使用硬编码 60/40 或不可中断 `time.Sleep`）。
- **`REQ-CORE-018`（注册与摘流防错序）**：`Registry.Register` 必须在所有 `RoleEntry` 完成 `Bind()` 且初始健康检查通过、`ready=true` 之后执行；`Registry.Deregister` 必须在 `ready=false` 之后、`DrainDelay` 之前执行。
- **`REQ-CORE-019`（统一 `HealthRunner`）**：业务面与管理面复用同一份 `HealthRunner`：支持并发有界探测、单探针超时、单飞合并（默认最小缓存窗口如 `500ms` 可配置）、内层 `recover()` 防崩进程、对外默认脱敏（仅返回 `ok`/`degraded`，详细错误仅记内部 `slog`）；当探测函数不响应取消超时后立即返回错误并记录泄漏告警日志，绝不阻塞调用请求直到 `WriteTimeout`。

```go
package host

type Component interface {
	Name() string
}

type Starter interface {
	OnStart(ctx context.Context) error
}

type Stopper interface {
	OnStop(ctx context.Context) error
}

type HealthChecker interface {
	Health(ctx context.Context) error
}

type TransportRole uint8

const (
	RoleUnknown TransportRole = iota
	RoleEntry   // HTTP / gRPC / Connect 对外入口
	RoleWorker  // Jobs Pool / MQ Consumer 后台工作
	RoleAdmin   // 内网管理面（metrics / readyz / pprof）
)

type EndpointAddr struct {
	Protocol string
	Addr     string
	Metadata map[string]string
}

type Transport interface {
	Component
	Role() TransportRole
	Bind(ctx context.Context) (EndpointAddr, error)
	Serve(ctx context.Context) error
	Drain(ctx context.Context) error
}

type Option func(*Host) error

func New(opts ...Option) (*Host, error)
func WithComponents(cs ...Component) Option
func WithTransports(ts ...Transport) Option
func WithRegistry(reg spi.Registry, inst spi.ServiceInstance) Option
func WithShutdownTimeout(d time.Duration) Option
func WithDrainDelay(d time.Duration) Option
func WithLogger(l *slog.Logger) Option
func (h *Host) Ready() bool
func (h *Host) Run(ctx context.Context) error
```

```mermaid
stateDiagram-v2
    [*] --> Phase1_Config: Load & Validate ConfigSource
    Phase1_Config --> Phase2_Components: Start Components (compCtx)
    Phase2_Components --> Rollback: OnStart error
    Phase2_Components --> Phase3_Transports: Bind() all & Launch Serve()
    Phase3_Transports --> Rollback: Bind error
    Phase3_Transports --> Phase4_Advertise: HealthRunner OK -> ready=true -> Registry.Register
    Phase4_Advertise --> Rollback: Health or Register error
    Phase4_Advertise --> Serving: Accepting traffic
    Serving --> Phase5_Drain: SIGINT / SIGTERM (shared deadline)
    Phase5_Drain --> Phase5a_Deregister: ready=false -> Registry.Deregister
    Phase5a_Deregister --> Phase5b_Delay: DrainDelay (interruptible by 2nd signal)
    Phase5b_Delay --> Phase5c_Entry: Drain RoleEntry (HTTP/gRPC; compCtx alive)
    Phase5c_Entry --> Phase5d_Worker: Drain RoleWorker & RoleAdmin
    Phase5d_Worker --> Phase6_Stop: cancel(compCtx) -> reverse OnStop -> wait Serve
    Rollback --> [*]
    Phase6_Stop --> [*]
```

---

## 5. `core/httpx` 规格（`REQ-CORE-020` – `REQ-CORE-030`）

- **`REQ-CORE-020`（固定不可错序中间件流水线）**：
  1. `RequestID`（`crypto/rand` 生成不可伪造 ID，写响应头与 ctx）；
  2. `AccessLog`（`defer` 归还 `statusWriter` 池；实现 `Unwrap() http.ResponseWriter`；跳过 `1xx` 锁定；使用 `slog.LogAttrs`）；
  3. `Recover`（检查 `committed` 标志防已写体损坏；记录真实 `request_id` 与堆栈；`http.ErrAbortHandler` 原样上抛）；
  4. `SecurityHeaders`（默认 `X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`、`Referrer-Policy: no-referrer`）；
  5. `MaxBody`（**始终**包装 `http.MaxBytesReader`，防止用户解压中间件绕过大小上限）；
  6. `UserPreAuthMiddleware`（可选）；
  7. `AuthGate`（校验唯一/命名方案，将 `Principal` 写入 `r.Context()`；401 基础设施错误记 `cause_chain`；403 记录审计日志且不向客户端暴露内部权限名）；
  8. `PostAuthMiddleware`（租户限流、审计日志、低基数指标，均可安全读取 `PrincipalFromContext(ctx)` 与 `RoutePattern(ctx)`）；
  9. `EndpointHandler`（泛型或 `Raw`；`Raw` 可直接通过 `PrincipalFromContext(r.Context())` 读取已认证主体）。
- **`REQ-CORE-021`（Go 1.22+ 原生路由语义）**：直接向 `http.ServeMux` 注册 `METHOD pattern`，恢复原生 `GET /v1/orders/{id}` 与 `POST /v1/orders/export` 共存优先级；允许 `GET /{$}`；保留尾斜杠子树匹配；对 404/405 统一返回结构化 JSON（405 `Allow` 自动含 `HEAD` 并放行组级 `OPTIONS`）；禁止系统路由静默劫持业务路由。
- **`REQ-CORE-022`（最小默认暴露面）**：业务监听口仅默认挂载极简 `/healthz`（返回 `{"status":"ok"}`），**默认关闭** `/docs`、`/docs/openapi.json` 及明细 `/readyz`（通过 `WithDocsEnabled(true)` 或独立 `AdminServer` 按需开启）。
- **`REQ-CORE-023`（统一结构体标签语法）**：废除 `bind:` 私有语法，全库与文档唯一规范为 `path:"id"`、`query:"page"`、`header:"X-Idempotency-Key"`、`default:"1"`、`json:"sku"`、`validate:"required,min=1,max=100,oneof=a|b,uuid,dive"`。
- **`REQ-CORE-024`（零 `unsafe.Pointer` 安全编译引擎）**：启动期单遍 `walkFields` 同时产出绑定计划、校验计划与只读端点元数据（终结 3 套遍历器分歧）；预计算字段路径 `[][]int` 与校验闭包，使用安全 `reflect.Value.FieldByIndex` 彻底根除 SIGSEGV 与越界读；所有反射型类型元信息在启动期缓存完毕。
- **`REQ-CORE-025`（校验与绑定 Fail-Fast）**：以下任意问题在 `New()` 期聚合为 `errors.Join` 直接拒绝启动：未知或畸形 `validate` 规则、非法 `default` 值、非 `string` 类型挂 `uuid|email|url|datetime`、`path`/`query`/`header` 与 `json` 同字段双标冲突、`nil` handler、`nil` middleware、空/小写 `Raw` 方法、`Timeout < 1ms`、`RequirePerm("")`、跨调用重复 `SecurityScheme`、未实现校验器的受保护端点。
- **`REQ-CORE-026`（校验语义修复）**：字符串 `min/max` 按 `utf8.RuneCountInString` 计长；实现真实 `dive` 递归校验切片/结构体；支持 `*T` 与 `[]Struct` 非 `required` 规则；`gt/gte/lt/lte` 不再静默跳过零值（改由指针或字段显式语义决定）；`url` 改用 `net/url.ParseRequestURI` 并限制 `http`/`https`；支持 `encoding.TextUnmarshaler`（原生适配 `time.Duration`、`netip.Addr`、自定义 UUID/Decimal）。
- **`REQ-CORE-027`（JSON 安全解析）**：有 JSON body 时强制校验 `Content-Type` 媒体类型为 `application/json`（防 Cookie CSRF）；默认 `DisallowUnknownFields()`；严格检测尾随垃圾（`dec.Decode(&struct{}{}) != io.EOF`）且保留 `http.MaxBytesError` → `413`。
- **`REQ-CORE-028`（流式、Multipart 与文件响应）**：因 `statusWriter` 实现 `Unwrap()`，`http.NewResponseController(w).Flush()`、`Hijack()` 与 `SetWriteDeadline()` 全面可用；提供 `httpx.Stream` 与 `multipart/form-data` 文件上传绑定辅助，不破坏默认 JSON 路径。
- **`REQ-CORE-029`（可插拔编解码器）**：通过 `WithResponseCodec`、`WithErrorCodec` 支持裸 JSON、`{"data":...}` 信封或企业自定义信封（如 RuoYi），并与 `contrib/openapi` 严格同源。
- **`REQ-CORE-030`（W3C `traceparent` 与 `RoutePattern`）**：严格按 W3C Trace Context 解析（拒绝全零 trace-id、大写 hex、版本 `ff`、非法长度），零切片分配；通过 `httpx.RoutePattern(ctx)` 向 `PostAuthMiddleware` 暴露匹配模板（低基数）。

---

## 6. 关键 Given-When-Then 验收用例

1. **SIGSEGV 回归**：Given 结构体字段 `CreatedAt time.Time \`json:"created_at" validate:"datetime"\``，When 调用 `httpx.New(...)`，Then 启动期立即返回明确错误（不再放行至请求期崩溃）。
2. **OOB 回归**：Given 结构体字段 `Flag [1]byte \`json:"flag" validate:"required"\``，When 在 `-race` 下发送 `[1]byte{0}` 与 `[1]byte{1}`，Then 准确判定空/非空且无越界读。
3. **`Raw` 读取身份**：Given 挂 `RequirePerm("files:read")` 的 `httpx.Raw` 端点，When 携带合法凭证请求，Then handler 内 `contract.PrincipalFromContext(r.Context())` 返回 `ok == true` 与准确 `Subject`/`Tenant`。
4. **Panic 带 `request_id` 与访问日志**：Given 端点触发 `panic("boom")`，When 客户端请求，Then 返回 HTTP 500 JSON 且响应体 `request_id` 等于 `X-Request-Id` 响应头，`AccessLog` 仍记录该 500 请求且不泄漏池对象。
5. **流式透传**：Given `Raw` 端点调用 `http.NewResponseController(w).Flush()`，When 请求经过完整默认中间件链，Then 返回 `err == nil` 且客户端分片收到响应。
6. **6 阶段停机顺序**：Given 注册了 `Component(DB)`、`Transport(HTTP, RoleEntry)`、`Transport(Jobs, RoleWorker)` 与 `Registry(NacosStub)`，When 触发 `SIGTERM`，Then 事件日志严格满足 `Bind -> HealthOK -> ReadyTrue -> Register -> ReadyFalse -> Deregister -> DrainDelay -> HTTPDrain(期间 Enqueue 成功) -> WorkerDrain -> StopDB`。
