# SDD 规格 02：精简 `kit/`、`contrib/` 生态适配与单体→微服务演进

本规格定义精炼版 Layer 1 `kit/*`（仅依赖 `core` + stdlib，经 Ruling S1-11 修订硬上限为 **总 LOC ≤ 2,300**）、独立模块 `contrib/*`、Java/Nacos 互通协议、企业内部 SDK `Extension/Bundle` 接入标准与单体→微服务演进参考样板。遵守 [架构宪法](constitution.md)（P1–P9）。

---

## 1. 精简 `kit/*` 逐包规格（3,319 → ≤ 2,300 LOC，Ruling S1-11）

全部 `kit/*` 包遵循统一构造器规范（P3）：选项签名为 `type Option func(*cfg) error`，拒绝或安全忽略 `nil` option，**删除全部 11 个无人接收的僵尸导出 `*Config` 结构体**；**严禁在 `kit/*` 手写 YAML、JWT/JWKS/OIDC、Prometheus 文本编码器或分布式 Tracer**（P9）。

> 注：下表逐包数字为原设计期的软参考目标，Stage 1 正式硬门禁为 `kit/` 合计 **≤ 2,300** 非测试 Go 物理行（Ruling S1-11；当前实测 `2,298` LOC，因诚实保留了 `Dynamic[T]`、`Savepoint`、分片限流、滚动窗口熔断器、`OutboundRoundTripper` 与进程内有界重试 `Pool` 等 v0.5 微服务韧性能力）。

| 子包 | LOC 天花板 | 删除 / 迁出项 | 保留与硬化的核心能力 | 需求编号 |
|---|---:|---|---|---|
| `kit/config` | **≤ 260** | 删 `yaml.go` (159)、`validate.go` (83)；YAML/Nacos 迁 `contrib/config/*` | `Load[T]`（stdlib JSON + Env + `os.Root` 限域 64KiB `secretfile` + `spi.ConfigSource`）、`TextUnmarshaler`/`time.Duration`、env/default 解析失败必报错、修复 acronym 蛇形转换、递归 `Redact[T]`（遍历指针/接口/结构体含嵌入字段/切片/数组/map 并做 `<cycle>` 环检测，保留 `TextMarshaler`，将带 `secret:"true"`/`mask:"true"`/`secretfile` 标签的结构体字段掩码为 `***REDACTED***`）、`Dynamic[T]`（`atomic.Pointer[T]` 校验通过才原子热换，非法/乱序保留旧值并触发回调） | `REQ-KIT-001`–`004` |
| `kit/data` | **≤ 220** | 删僵尸 `options.go` 与无 pool 标识的 `sqltx.NewContext`；`pgx`/`gorm`/`migrate` 迁 `contrib/data/*` | 实现 `spi.TxManager`（`WithIsolation`/`WithReadOnly`/`WithSavepoint`）；Savepoint 统一标准 SQL `SAVEPOINT` / `ROLLBACK TO SAVEPOINT` / `RELEASE SAVEPOINT`（兼容 Postgres/MySQL/SQLite）+ `defer recover()` 回滚 + `context.WithoutCancel(ctx)`；`sqltx.DBTX` 补 `PrepareContext` 兼容 `sqlc`；`NewDB` 启动期 `PingContext` Fail-Fast 并实现 `host.Component`（`Starter`/`Stopper`/`HealthChecker`）；去掉每事务额外起协程的 `withTimeout`（改由 `ctx` 取消 + 驱动超时控制） | `REQ-KIT-005`–`008` |
| `kit/obs` | **≤ 200** | 删残缺 `metrics.go` (256)、伪 `trace.go` (130)、重复 `readyzHandler` (~80)、错位 `HTTPMetricsMiddleware` (~80)、死 `Now`/`AdminServerConfig`；迁 `contrib/obs/{otel,prom}` | `NewLogger`（`slog` + `slog.LevelVar` 动态调级 + `r.Clone()` 兼容 `slog.NewMultiHandler` + 递归敏感键/值脱敏 + 注入 `spi.TraceExtractor`）；`AdminServer` 实现 `host.Transport`（`RoleAdmin`）、复用 `host.HealthRunner`、默认强制绑定回环/内网地址、补齐 `ReadTimeout`/`WriteTimeout`/`IdleTimeout`/`MaxHeaderBytes`、提供 `WithMetricsHandler(http.Handler)` 与 `GGO_PPROF_ENABLED` 开关 | `REQ-KIT-009`–`011` |
| `kit/resilience` | **≤ 280** | 删 `options.go` 样板；分布式限流迁 `contrib/resilience/redis` | 分片本地 `spi.Limiter`（**先判单 key 后扣全局**防噪声邻居、拒 `NaN`/`Inf` 速率、按可信代理策略取客户端 IP、防 LRU 驱逐绕过）；`RateLimit` 与 `MaxInFlight` 均经 `contract.Error` 写出 JSON 429 并用 `math.Ceil` 计算 `Retry-After`；滚动窗口错误率 + 轮次隔离 `CircuitBreaker`（带 `ctx` 与 `OnStateChange` 钩子）；`Retry`（校验负延迟 + 抖动 + `OnRetry`）；出站 `OutboundRoundTripper`（剩余 Deadline 预算 + 熔断 + 幂等重试） | `REQ-KIT-012`–`015` |
| `kit/auth` | **≤ 120** | 删自研 `jwt.go` (339)、`jwks.go` (229)；迁 `contrib/auth/oidc` | 硬化 `APIKeyVerifier`（每 key 绑定独立 `Subject`/`Tenant`/`Roles`/`Perms`、支持原子轮换、恒时比对、校验报错绝不回显明文密钥）+ 可选 RBAC 策略辅助函数 | `REQ-KIT-016`–`017` |
| `kit/jobs` | **≤ 160** | 删死字段 `IdempotencyKey`、空 `Routes()` 方法与假持久化承诺；持久队列迁 `contrib/broker/*` | 定位为诚实的进程内有界 `Pool`（实现 `host.Transport`，`RoleWorker`）；`Payload []byte`；任务内层 `recover()` 防崩溃且保证 `w.active` 递减；从 `Enqueue(ctx)` 复制 `trace_id`/`request_id`（脱离请求取消但保留追踪）；指数退避重试 + `OnError` / 死信通知回调 | `REQ-KIT-018`–`020` |

### 关键 Go 签名契约

```go
// kit/config
type Dynamic[T any] struct { /* atomic.Pointer[T] */ }
func Load[T any](opts ...Option) (*T, error)
func Watch[T any](ctx context.Context, src spi.ConfigSource, onErr func(error), opts ...Option) (*Dynamic[T], error)
func (d *Dynamic[T]) Get() *T
func Redact[T any](v *T) map[string]any // 递归指针、切片、map、嵌入结构体

// kit/jobs
type Job struct {
	Type       string
	Payload    []byte
	TraceID    string
	RequestID  string
	Timeout    time.Duration
	MaxRetries int
}
func NewPool(opts ...PoolOption) (*Pool, error) // 实现 host.Transport (RoleWorker)

// kit/resilience
func NewLocalLimiter(opts ...LimiterOption) (spi.Limiter, error)
func NewCircuitBreaker(opts ...BreakerOption) (*CircuitBreaker, error)
func OutboundRoundTripper(base http.RoundTripper, opts ...OutboundOption) (http.RoundTripper, error)
```

---

## 2. 独立模块 `contrib/*` 矩阵（`REQ-ECO-001` – `REQ-ECO-010`）

每个 `contrib/<cat>/<name>/` 拥有独立 `go.mod`，封装业界顶级成熟 SDK，绝不污染 `core/` 或 `kit/`。

| 模块路径 | 底层成熟 SDK | 实现的 `core/spi` 或 `host` 契约 | 关键安全与生产硬约束 |
|---|---|---|---|
| `contrib/config/yaml` | `gopkg.in/yaml.v3` | `spi.ConfigSource` / 解码器 | 完整支持锚点、多行标量、块序列、结构体切片、流式语法与转义 |
| `contrib/config/nacos` | `github.com/nacos-group/nacos-sdk-go/v2` | `spi.ConfigSource` + `host.Component` | 初始化有超时；建监听后补读防读写间隙；按版本拒收乱序/非法更新并保留旧配置；`OnStop` 取消订阅并关闭客户端 |
| `contrib/registry/nacos` | `github.com/nacos-group/nacos-sdk-go/v2` | `spi.Registry` + `spi.Discovery` + `host.Component` | 对齐 Spring Cloud Alibaba 元数据（`namespace`/`group`/`cluster`/`weight`/`ephemeral`/协议版本）；由 `Host` Phase 4 自动注册、Phase 5 排空前摘除；注册结果未知或失败时撤销就绪并回滚 |
| `contrib/obs/otel` | `go.opentelemetry.io/otel` + OTLP | `spi.TraceExtractor` + HTTP/gRPC/MQ 拦截器 + `host.Component` | W3C `traceparent`/`tracestate` 跨进程传播；`OnStop` 有界刷出未发送 Span |
| `contrib/obs/prom` | `github.com/prometheus/client_golang` | `http.Handler`（挂 `AdminServer`）+ 后置指标中间件 | `r.Method` 白名单防 OOM；`RoutePattern(ctx)` 低基数；支持 Trace Exemplars 与 Go 运行时/GC 指标 |
| `contrib/auth/oidc` | 成熟 JWT/JWKS/OIDC 库 | `contract.AuthVerifier` + `host.Component` | 全算法（`HS256`/`RS256/384/512`/`ES256/384`/`PS256`/`EdDSA`）；强制禁对称/非对称混用、强制 `exp`、HS256 ≥32B、RSA ≥2048bit；单槽位 singleflight + 刷新冷却 + 未知 `kid` 负缓存；跳过单个不支持 JWK 不炸全集；强制 HTTPS + 禁重定向；`OnStop` 停止后台刷新 |
| `contrib/transport/grpc` | `google.golang.org/grpc` | `host.Transport` (`RoleEntry`) | 与 `httpx` 共享 `contract.Error` ↔ gRPC Status、`Principal`、显式 `AuthPolicy` 与 OTel 拦截器 |
| `contrib/transport/connect` | `connectrpc.com/connect` | `host.Transport` (`RoleEntry`) | 兼容 HTTP/1.1+2、gRPC 与 gRPC-Web |
| `contrib/data/pgx` / `gorm` / `migrate` | `jackc/pgx/v5` / `gorm.io/gorm` / `pressly/goose/v3` | `spi.TxManager` + `host.Component` | 同池复用检验、标准 Savepoint、panic 回滚、连接池统计指标、版本化迁移 CLI |
| `contrib/broker/nats` / `kafka` / `rocketmq` | 对应官方 Go SDK | `spi.Publisher` / `spi.Subscriber` + `host.Transport` (`RoleWorker`) | 配合事务 Outbox 表与消费端业务幂等键（Inbox 去重表），处理重投、毒消息与死信 |
| `contrib/resilience/redis` | `github.com/redis/go-redis/v9` | `spi.Limiter` + 幂等锁 | GCRA / Lua 原子限流；故障模式可显式选 fail-open 或 fail-closed |
| `contrib/openapi` | stdlib + 可选 Scalar UI 静态资源 | 消费 `httpx` 启动期预构建只读端点元数据 | 启动期一次生成并缓存只读字节；`$ref` `components/schemas` 去重；按 `ErrorSpec` 分状态码输出错误响应；与 `ResponseCodec`/Envelope 严格一致；修复 `204`/`[]byte`/嵌入结构体/可空指针/合法 `security`；对接 `oapi-codegen`/`openapi-generator` 生成 Go/Java/TS 客户端 |

### Java / Spring Cloud Alibaba（Nacos）双向互通验收标准（`REQ-ECO-011`）
1. **双向服务发现**：Go 服务（`contrib/registry/nacos`）与 Java Spring Cloud Alibaba 服务互查实例列表、权重与协议标签；滚动重启期间记录打到旧实例的最后一次请求时间戳，要求摘流收敛后 0 失败请求。
2. **动态配置热更与回滚**：在 Nacos 修改 `MaxItems` 从 `100` → `200`，Go 服务 `Dynamic[T]` 在 SLA 内无重启生效；推送非法值 `-1` 时 Go 服务拒绝切换、保持 `200` 并触发错误告警指标；回滚至 `100` 后恢复。
3. **跨语言契约与追踪**：Java OpenFeign 客户端经 `contrib/openapi` 生成的 SDK 调用 Go 服务成功、401、403、409、422 五类路径；OTel 链路追踪中 Go Span 与 Java Span 位于同一 `trace_id`。

---

## 3. 企业自定义内部组件与内部 SDK 扩展规格（`REQ-ECO-012` – `REQ-ECO-014`）

统一采用 **`Extension / Bundle` 模式**（零魔法、零全局注册表、编译期类型安全）：
1. 企业内部 SDK（如公司 SSO、自研 RPC、风控引擎、加密机、审计总线）在其独立模块内提供：
   - 类型化配置结构（可嵌入服务根配置并支持 `Dynamic[T]` / `Redact`）；
   - 带校验构造函数 `New(opts ...Option) (*Client, error)`；
   - 实现 `host.Component`（以及可选 `host.Starter`、`host.Stopper`、`host.HealthChecker`、`contract.AuthVerifier` 或 `host.Transport`）。
2. 业务服务入口 `cmd/<svc>/main.go` 单行装配：`host.WithComponents(corpSDK)`，自动获得顺序启动、统一 `/readyz` 与逆序关闭。
3. 业务域 `internal/modules/<domain>/{domain,app}` 仅声明自身消费方小接口（Port），**禁止直接 import 企业 SDK 或 `contrib/*`**（由 `analyzer` `GGO001` 机械拦截）。

---

## 4. 单体 → 微服务平滑演进参考样板（`REQ-ECO-015` – `REQ-ECO-020`）

### 4.1 重构 `examples/order` 为标准 Clean Architecture + 适度 DDD 样板

```text
examples/internal/modules/order/
├── domain/          # 零外部依赖：不 import core/net/http/sql
│   ├── order.go     # 聚合根、Status 枚举、Pay/Cancel 不变量与领域哨兵错误
│   └── ports.go     # 消费方小接口：OrderRepo(ctx)、PricingPort(ctx)、OutboxWriter(ctx)
├── app/             # UseCase 编排层：仅依赖 domain/ + spi.TxManager + context.Context
│   └── service.go   # 接收 Command{Actor, IdempotencyKey, ...}，全程透传 ctx，含金额溢出校验
├── contract/        # 单体跨模块唯一公开包（GGO001 守护）
├── adapter/
│   ├── httpx/       # HTTP DTO → app.Command；ErrorMapper 映射领域错误；显式 ErrorSpec 声明
│   ├── grpcx/       # 同一 app.Service 零改动挂载 gRPC Transport
│   ├── sqlrepo/     # 条件更新（WHERE tenant=? AND id=? AND status='pending'）+ 同事务写 Outbox
│   └── pricing/     # local.go（单体进程内直调）与 remote.go（拆服务切 Nacos + gRPC/HTTP）
└── module.go        # 薄装配
```

- **单进程模块化单体**：`examples/cmd/monolith/main.go` 装配 `pricing.NewLocal(...)` + `sqlrepo` + `httpx`。
- **拆出微服务**：`examples/cmd/order-svc/main.go` 仅切换 `pricing.NewRemote(discovery, breaker, retry)` 并挂 `contrib/{config/nacos,registry/nacos,obs/otel}`，**`domain/` 与 `app/` 零行代码修改**；两套装配必须跑通同一套契约等价测试矩阵（金额单位、租户隔离、缺货、过期、取消、幂等重复提交、超时后查询结果）。
- **克制 DDD**：仅在具备资金/租户/状态机强不变量的写侧使用聚合根与 Outbox；后台列表查询直查数据库，不堆砌通用仓储基类。

### 4.2 治理 `examples/ruoyi` 与 `examples/migration`
- 移出 `examples/ruoyi/ui`（28,428 行 Vue2 与 276MB `node_modules`），改为版本化外部拉取脚本（校验和 + 许可说明 + 开发代理）。
- 全量示例迁入独立 `examples/go.mod`，将 `modernc.org/sqlite` 与 `golang.org/x/crypto` 彻底隔离出框架依赖树。
- Stage 0 先修 `PUT /system/user/authRole` 等全部 `RequireAuth()` 提权、未验签审计日志伪造、`WithStrictAuth(true)`、DB `OnStop` 关闭与 `examples/migration` 数据竞态；Stage 2 对齐 `roleStatus`/`deptTree`/`get*` 等前后端契约漂移并接入 `kit/data.TxManager`。
- 将混入 `examples/` 的内部回归夹具（`apimigration`、`distributed_boundary_test.go`、`failure_replay_test.go`）迁至内部测试目录，消除误导。
