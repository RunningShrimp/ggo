# Stage 1 SDD：中间件极速兼容、ConnectRPC 与客户端治理（`v1.1–v1.2`）

- 文档状态：已验收（`v1.2.0`；依赖 Stage 0 / `v1.0.0` SPI 冻结与宪法修订案 A-1）
- 目标版本：`v1.1.0` – `v1.2.0`
- 需求范围：`REQ-V2-S1-001` – `REQ-V2-S1-015`
- 上游依据：[roadmap-v1-to-v2.md](../../roadmap-v1-to-v2.md)、[SDD v2 契约注册表](README.md)、[constitution.md](../constitution.md)
- 权威符号约定：本文涉及的跨阶段包路径、类型名、函数名与 CLI 命令严格逐字复用 [SDD v2 权威符号注册表](README.md)。

---

## 1. 目标版本、需求清单与宪法/LOC 预算影响

### 1.1 阶段目标

在 Stage 0 冻结跨传输 SPI、`testkit/spitest` 六套契约测试套及 `core/httpx` 挂载能力（`(*Server).Mount`、`WithTLSConfig`、`WithH2C`、`WriteTimeout=0`）的基础上，Stage 1 解决三个核心工程问题：

1. **高杠杆生态兼容**：以 **1 个 ConnectRPC 适配器 + 2 个生态桥（`watermill`/`koanf`）+ 4 个 Tier-2 刚需适配器（`kafka`/`k8s`/`etcd`/`sentinel`）** 撬动 50+ 企业中间件，拒绝维护数十个厂商 SDK 的重复封装。
2. **纯标准库客户端治理**：补齐 `spi.Discovery` 的框架级消费者（`kit/client`），提供可诊断 `Selector`（`P2C`/`WRR` + 泳道过滤）、出站弹性预算、`traceparent`/`baggage` 全链路透传以及无第三方依赖的 gRPC resolver 桥接契约。
3. **零魔法企业级接入与真实异构互通**：提供 `kit/defaults.EnterpriseSuite`、`kit/config.LoadLayered[T]` + `(*Dynamic[T]).OnChange`、`ggo add` / `ggo gen adapter` 脚手架（新适配器 < 4 小时过 `spitest`），并将 `examples/interop-nacos-java` 升级为支持真实 Podman Nacos + JVM Sidecar 的互通测试夹具。

### 1.2 需求清单（`REQ-V2-S1-001` – `REQ-V2-S1-015`）

| 编号 | 需求标题 | 交付模块 / 命令 | 优先级 | 关键验收口径 |
|---|---|---|---|---|
| `REQ-V2-S1-001` | ConnectRPC 原生单端口适配器 | `contrib/transport/connect` | P0 | 通过 `(*httpx.Server).Mount` 同端口支持 Connect/gRPC/gRPC-Web；复用 `contract.Authenticator`、`contract.Error`（含 `Code`/`Hint`/`Fields`）、`protovalidate` Hook 与 `spi.Middleware`；兼容 `GGO004` |
| `REQ-V2-S1-002` | Watermill 万能消息桥与 CloudEvents | `contrib/broker/watermill` | P0 | CloudEvents v1.0 Binary-Mode 头映射、`watermill-sql` Outbox 桥接、`host.NewWorkerTransport` 有序摘流、Ack/Nack Panic 安全回滚；过 `spitest.TestBroker` |
| `REQ-V2-S1-003` | 纯 Go Kafka 高吞吐适配器 | `contrib/broker/kafka` | P1 | 基于 `twmb/franz-go`（零 CGO）；实现 `spi.Publisher`/`spi.Subscriber`/`host.Transport`；暴露 `Client()` 原生句柄逃生舱；过 `spitest.TestBroker` |
| `REQ-V2-S1-004` | Koanf 万能配置桥 | `contrib/config/koanf` | P0 | 实现 `spi.ConfigSource`；零全局 `koanf` 单例；解锁 20+ 配置源；Watch 可取消且无 goroutine 泄漏；过 `spitest.TestConfigSource` |
| `REQ-V2-S1-005` | 零 `client-go` K8s ConfigMap/Secret 源 | `contrib/config/k8s` | P1 | 仅依赖 stdlib + `fsnotify`；监听原子 `..data` 符号链接轮转；经 `os.OpenRoot` 限域读取；过 `spitest.TestConfigSource` |
| `REQ-V2-S1-006` | etcd v3 租约注册与发现 | `contrib/registry/etcd` | P1 | 基于 `etcd/clientv3`；Lease KeepAlive 续租与断链重建、多端点 `EndpointAddr.Metadata` 完整序列化、`Watch` 闭环重读、暴露 `Client()`；过 `spitest.TestRegistryDiscovery` |
| `REQ-V2-S1-007` | Sentinel 动态流控适配器 | `contrib/resilience/sentinel` | P1 | 封装 `alibaba/sentinel-golang` + Nacos 规则动态加载；触发流控映射为 `contract.KindRateLimited`（gRPC `RESOURCE_EXHAUSTED` / HTTP 429）；过 `spitest.TestLimiter` |
| `REQ-V2-S1-008` | 纯标准库 `Selector` 与负载均衡 | `kit/client` | P0 | `NewSelector` 消费 `spi.Discovery`/`spi.Watcher`；支持 `P2C`、`WRR`；可组合 `Filter`（version/zone/swimlane/canary）及结构化诊断 `ErrNoMatchingInstances` |
| `REQ-V2-S1-009` | 出站弹性客户端与预算传播 | `kit/client` | P0 | `OutboundClient` 维护按服务隔离的熔断器注册表、重试预算（含 `Retry-After` 尊重与非幂等禁重试）、剩余截止时间预算；零跨 `kit` 依赖 |
| `REQ-V2-S1-010` | W3C 跨传输上下文透传与 gRPC Resolver 桥 | `kit/client` + `contrib/transport/grpc` | P0 | `traceparent` + `baggage`（含泳道/租户键）跨 HTTP/gRPC/Connect/MQ 一致透传；`kit/client.GRPCResolverBuilder` 零第三方依赖桥接 `contrib/transport/grpc` |
| `REQ-V2-S1-011` | 企业级默认装配套件 | `kit/defaults`（+ 可选 `contrib/defaults`） | P1 | 暴露 `EnterpriseSuite` 组合 OTel/Prom/Slog/Admin/Resilience/Auth 到 `host.Suite`；严格遵守 `kit/` 零跨 `kit` 与零第三方依赖边界 |
| `REQ-V2-S1-012` | 多层配置合并与热更新回调回滚 | `kit/config` | P0 | `LoadLayered[T]`（defaults → base → env → remote → env vars → secretfile）+ `(*Dynamic[T]).OnChange`（支持 `slog.LevelVar`/限流阈值热更，任一回调报错原子回滚） |
| `REQ-V2-S1-013` | `ggo add` 与 `ggo gen adapter` 脚手架 | `cmd/ggo` | P0 | 生成独立 `go.mod`、`GGO003`/`GGO008` 合规构造器、`spitest` TCK 测试、Podman 集成测试模板并自动执行 `go work use`；新适配器接入 < 4h |
| `REQ-V2-S1-014` | 真实 Nacos + JVM + Sentinel 互通夹具 | `examples/interop-nacos-java` | P0 | 保留默认离线 `httptest.Server` CI Profile；新增 `interop_live` build tag 驱动真实 Podman Nacos Server + JVM Spring Cloud Alibaba / Dubbo Triple Sidecar |
| `REQ-V2-S1-015` | Strangler-Fig 迁移样板与分级目录 | `docs/` + `contrib/CATALOG.md` | P1 | Gin/Echo/Chi 外入内（`gin.WrapH`）与内包外（`(*httpx.Server).Mount`）双向迁移样板；发布 `contrib/CATALOG.md` 三级支持矩阵 |

### 1.3 宪法与 LOC 预算影响（对照修订案 A-1）

全部 9 条工程铁律（`P1`–`P9`）保持不变，本阶段对五模块非测试 Go LOC 预算影响如下：

| 模块 | 当前基线 (`v0.6-rc`) | A-1 提议上限 | Stage 1 预估净增 | Stage 1 后累计预估 | 剩余额度（留给 Stage 2–3） |
|---|---:|---:|---:|---:|---:|
| `core/` | 2,774 | 3,400 | **0**（复用 Stage 0 冻结 SPI） | ~3,200（含 Stage 0） | ~200 |
| `kit/` | 2,298 | 3,300 | **+600 ~ +660**（`client` ~400、`defaults` ~110、`config` ~120） | ~2,930 | ~370（留给 `outbox`/`IdempotencyMiddleware`/`TraceBuffer`） |
| `analyzer/` | 1,097 | 1,600 | **0**（`GGO010`–`014` 在 Stage 2） | ~1,097 | ~503 |
| `cmd/ggo/` | 1,450 | 2,400 | **+280 ~ +320**（`add`/`gen adapter` + `embed` 模板） | ~1,750 | ~650 |
| `testkit/` | 350 | 950 | **0**（复用 Stage 0 `spitest`） | ~850（含 Stage 0） | ~100 |
| `contrib/*`（7 个新模块） | 5,410（11 模块） | 独立 `go.mod`（不占五模块上限） | 按模块独立治理（建议单模块 250–600 LOC） | — | — |

> **关键依赖边界核查（来自 `scripts/ci_local.sh` 实测）**：
> 当前 `scripts/ci_local.sh` 第 107–119 行强制检查两点：① `kit/` 仅允许导入 `core/` + Go 标准库；② 任意 `kit/<A>` 禁止导入 `kit/<B>`。由此识别出 **3 处必须显式设计解耦的架构边界**：
> 1. **`kit/defaults.EnterpriseSuite`**：不能直接导入 `kit/obs`、`kit/resilience`、`kit/auth`、`kit/config` 或 `contrib/*`（完整取舍方案见 §3.4.1）。
> 2. **`kit/client.OutboundClient`**：不能导入 `kit/resilience`；应通过最小局部契约（接口注入或内部轻量化熔断/重试状态机）实现零跨 `kit` 依赖，并允许调用方显式接入 `kit/resilience` 适配器（见 §3.3.2）。
> 3. **`kit/client.GRPCResolverBuilder`**：不能导入 `google.golang.org/grpc/resolver`；`kit/client` 导出纯标准库快照/订阅桥接契约，薄 `resolver.Builder` 实现落在 `contrib/transport/grpc`（见 §3.3.4）。

---

## 2. 架构与关键流程 Mermaid 图

### 2.1 ConnectRPC + `httpx.Mount` + `spi.Middleware` 单端口请求流

```mermaid
flowchart LR
    Client["Client (Connect / gRPC / gRPC-Web)"]
    HTTPX["core/httpx Server (h2c / TLS, WriteTimeout=0)"]
    AUTH["PreAuth + contract.Authenticator (Fail-Closed)"]
    MOUNT["(*Server).Mount (prefix=/pkg.Svc/)"]
    ADAPT["contrib/transport/connect Handler"]
    MW["spi.Middleware Chain (OTel / Trace / Budget / RateLimit)"]
    VAL["protovalidate CEL Interceptor"]
    BIZ["Business Service Handler"]
    ERR["contract.Error <-> connect.Error (Code/Hint/Fields)"]

    Client --> HTTPX
    HTTPX --> AUTH
    AUTH --> MOUNT
    MOUNT --> ADAPT
    ADAPT --> MW
    MW --> VAL
    VAL --> BIZ
    BIZ --> ERR
    ERR --> ADAPT
    ADAPT --> Client
```

### 2.2 `kit/client` `Selector` + `Discovery` + `Watcher` + `P2C`/`WRR` + 泳道过滤流

```mermaid
flowchart TD
    CALL["OutboundClient.Do / gRPC Client"]
    SEL["Selector.Select(ctx, service, opts)"]
    DISC["spi.Discovery.Instances / spi.Watcher"]
    SNAP["Immutable Atomic Snapshot (Endpoint Slice)"]
    FILT["Composable Filter Chain (version -> zone -> swimlane -> canary)"]
    DIAG["ErrNoMatchingInstances (stage counts + active labels)"]
    BAL["Balancer (P2C EWMA / Smooth WRR)"]
    BRK["Per-Service Breaker + Retry Budget + Deadline Check"]
    PROP["W3C traceparent + baggage Injector"]
    NET["Target Endpoint (HTTP / gRPC / Connect)"]

    DISC -->|"initial read + watch update"| SNAP
    CALL --> SEL
    SEL --> SNAP
    SNAP --> FILT
    FILT -->|"0 instances left"| DIAG
    FILT -->|"candidates > 0"| BAL
    BAL --> BRK
    BRK --> PROP
    PROP --> NET
    NET -->|"latency / err feedback"| BAL
    NET -->|"success / fail record"| BRK
```

### 2.3 `ggo add` 与 `ggo gen adapter` 开发者工作流

```mermaid
flowchart LR
    DEV["Developer / AI Agent"]
    CLI_ADD["ggo add <contrib>"]
    CAT["contrib/CATALOG.md Metadata"]
    MOD["go.work + target go.mod + wiring snippet"]
    CLI_GEN["ggo gen adapter <port> <name>"]
    SCAF["Scaffold: adapter.go + go.mod + spitest_test.go + integration_test.go"]
    TCK["testkit/spitest (6 Contract Suites)"]
    POD["Podman Integration Test (build tag: integration)"]
    GATE["bash scripts/ci_local.sh (GOWORK=off + GGO001-009)"]

    DEV --> CLI_ADD
    CLI_ADD --> CAT
    CAT --> MOD
    DEV --> CLI_GEN
    CLI_GEN --> SCAF
    SCAF --> TCK
    TCK --> POD
    POD --> GATE
```

---

## 3. 详细设计与精确 Go 契约

> 源码校对（S1-T1）
>
> `core/httpx` 的挂载选项为 `EndpointOption`。`core/spi` 将普通订阅和显式确认分为两个接口，Go 不支持同名重载。下文按已冻结契约分别实现。GGO008 要求返回错误的构造器通过函数选项接收 SQL 执行器、Discovery 或 Selector。

### 3.1 `contrib/transport/connect`：原生挂载 `core/httpx` 的 ConnectRPC 适配器（`REQ-V2-S1-001`）

#### 3.1.1 设计原则

不引入独立监听端口，直接复用 `core/httpx`（Go `1.22+ ServeMux` + Stage 0 新增的 `WithH2C`、`WithTLSConfig`、`WithWriteTimeout(0)` 与 `(*Server).Mount`），在同一 TCP 端口同时服务 REST JSON、Connect HTTP/1.1+2、gRPC HTTP/2 与 gRPC-Web。

#### 3.1.2 核心 Go 契约

```go
package connecttransport

import (
	"context"
	"net/http"

	"connectrpc.com/connect"
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
)

// ProcedurePolicy 显式声明单个 Connect/gRPC Procedure 的鉴权策略（GGO004 兼容）。
type ProcedurePolicy struct {
	Policy contract.AuthPolicy // 0 = PolicyUnset，默认 Fail-Closed 拒绝
	Perm   string
}

// ValidatorFunc 抽象 protovalidate CEL 等启动期预编译校验器钩子。
// 返回 *contract.Error (KindInvalidArgument + FieldViolation[]) 以直通结构化细节。
type ValidatorFunc func(ctx context.Context, msg any) error

type Option func(*config) error

func WithAuthenticator(a contract.Authenticator) Option
func WithProcedurePolicy(procedure string, policy ProcedurePolicy) Option
func WithMiddleware(mws ...spi.Middleware) Option
func WithErrorMapper(mapper contract.ErrorMapper) Option
func WithValidator(fn ValidatorFunc) Option
func WithMaxRecvBytes(n int64) Option
func WithHandlerOptions(opts ...connect.HandlerOption) Option
func WithLogger(l *slog.Logger) Option

// Adapter 封装拦截器链与策略表，用于挂载到 core/httpx.Server。
type Adapter struct{ /* unexported fields */ }

func New(opts ...Option) (*Adapter, error)

// HandlerOptions 返回注入了 Recovery/Trace/Auth/spi.Middleware/Validator/ErrorMap 的 connect.HandlerOption。
func (a *Adapter) HandlerOptions() []connect.HandlerOption

// Mount将 Connect/gRPC 生成的 (pattern, handler) 挂载到 httpx.Server，
// 保持显式策略检查与 GGO004 静态可见性。
func (a *Adapter) Mount(srv *httpx.Server, pattern string, handler http.Handler, opts ...httpx.EndpointOption) error

// ToConnectError 与 FromConnectError 完成 contract.Error <-> *connect.Error 双向映射，
// 并保留 Code、Hint 与 Fields 结构化 detail（proto/JSON detail payload）。
func ToConnectError(err error, mapper contract.ErrorMapper) *connect.Error
func FromConnectError(err error) *contract.Error
```

#### 3.1.3 关键契约与安全约束（`P4`/`P5`/`P7`/`P8`）

1. **鉴权复用与 Fail-Closed**：`authInterceptor` 提取 `contract.Credentials`（`Scheme: "bearer"`, `Token`, `Metadata` 映射自 `req.Header()`, `RemoteAddr`, `TLS`），调用 Stage 0 冻结的 `contract.Authenticator.Authenticate`。未在 `policies` 登记或 `Policy == contract.PolicyUnset` 的 procedure 一律返回 `connect.CodePermissionDenied`；鉴权通过后注入 `contract.ContextWithPrincipal(ctx, p)`。
2. **结构化错误双向保真**：复用 `core/contract/error.go` 全部 9 个 `ErrorKind`（`KindInvalidArgument`→`CodeInvalidArgument`、`KindUnauthenticated`→`CodeUnauthenticated`、`KindForbidden`→`CodePermissionDenied`、`KindNotFound`→`CodeNotFound`、`KindConflict`→`CodeAlreadyExists`、`KindRateLimited`→`CodeResourceExhausted`、`KindInternal`→`CodeInternal`、`KindUnavailable`→`CodeUnavailable`）；非 `Public()` 错误强制脱敏为 `"internal server error"`，公开错误通过 `connect.NewErrorDetail` 附带 `{"code","hint","fields"}`。
3. **跨传输 `spi.Middleware` 桥接**：Unary RPC 构造 `spi.CallMeta{Transport: "connect", Operation: req.Spec().Procedure, Metadata: ..., Principal: ..., IdempotencyKey: req.Header().Get("Idempotency-Key"), TraceParent: req.Header().Get("traceparent")}`，将后续执行包入 `spi.Invoker`，使 OTel、限流、预算、幂等中间件无需重写。
4. **`GGO004` 兼容性**：`(*Adapter).Mount` 调用 `(*httpx.Server).Mount` 时，若该 pattern 下所有 procedure 已显式登记策略，则向 `httpx.Server` 传入声明式策略标记，避免 `Mount` 层误报未鉴权，同时由拦截器按 procedure 粒度二次强制校验。
5. **流式取消与超时**：`WithWriteTimeout(0)` 须在 `httpx.New` 中显式开启以支持 server-streaming / bidi-streaming；`ctx.Done()` 自动级联取消流式 handler 与 `protovalidate` 执行；单消息最大体积默认 `4 MiB`（`WithMaxRecvBytes` 可调，拒绝 `<= 0`）。

---

### 3.2 高杠杆生态桥与 Tier-2 适配器（`REQ-V2-S1-002` – `REQ-V2-S1-007`）

所有新增适配器均遵循黄金样板 [contrib/data/pgx/pgx.go](../../../contrib/data/pgx/pgx.go) 的设计纪律：独立 `go.mod`、`GGO008` 函数选项（防御 `nil` option）、薄生命周期封装（`OnStart`/`OnStop`/`Health`）、原生句柄逃生舱、以及 100% 通过 `testkit/spitest`。

#### 3.2.1 `contrib/broker/watermill`：CloudEvents v1.0 万能消息桥（`REQ-V2-S1-002`）

```go
package watermillbroker

import (
	"context"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/ThreeDotsLabs/watermill/message"
)

// CloudEvents v1.0 Binary-Mode 标准头映射常量。
const (
	CESpecVersion   = "ce-specversion"   // 固定 "1.0"
	CEID            = "ce-id"            // <-> spi.Message.ID
	CESource        = "ce-source"        // <-> spi.Message.Source
	CEType          = "ce-type"          // <-> spi.Message.Type
	CESubject       = "ce-subject"       // <-> spi.Message.Subject
	CETime          = "ce-time"          // <-> spi.Message.Time (RFC3339Nano)
	CEDataSchema    = "ce-dataschema"
	CETraceParent   = "traceparent"      // <-> spi.Message.TraceParent
	CEIdempotency   = "ce-idempotencykey" // <-> spi.Message.IdempotencyKey
)

type Option func(*config) error

func WithName(name string) Option
func WithPublisher(pub message.Publisher) Option
func WithSubscriber(sub message.Subscriber) Option
func WithDefaultSource(src string) Option
func WithDrainTimeout(d time.Duration) Option
func WithDLQPublisher(pub message.Publisher, topic string) Option
func WithLogger(l *slog.Logger) Option

type Broker struct{ /* unexported fields */ }

func New(opts ...Option) (*Broker, error)
func (b *Broker) Publish(ctx context.Context, msg spi.Message) error
func (b *Broker) Subscribe(ctx context.Context, topic string, fn func(context.Context, spi.Message) error) error
func (b *Broker) SubscribeDelivery(ctx context.Context, topic string, fn func(context.Context, spi.Delivery) error, opts ...spi.SubscribeOption) error
func (b *Broker) AsWorkerTransport() host.Transport // 内部委托 host.NewWorkerTransport
func (b *Broker) Publisher() message.Publisher      // 原生逃生舱
func (b *Broker) Subscriber() message.Subscriber    // 原生逃生舱

// ToWatermillMessage / FromWatermillMessage 纯函数 CloudEvents Binary-Mode 编解码。
func ToWatermillMessage(msg spi.Message, defaultSource string) (*message.Message, error)
func FromWatermillMessage(topic string, wm *message.Message) spi.Message

// NewSQLOutboxBridge 封装 watermill-sql 事务内发布器桥接（仅依赖标准 *sql.DB，不强绑 ORM）。
func WithSQLExecutor(db SQLExecutor) SQLBridgeOption // *sql.DB 或 *sql.Tx
func NewSQLOutboxBridge(opts ...SQLBridgeOption) (message.Publisher, error)
```

**关键语义**：
- `Subscribe` 通过 `host.NewWorkerTransport` 注册为 `RoleWorker`：停机时**先取消拉取 `ctx`，再等待在途 handler 完成**（修复 Stage 0 识别的 `RoleWorker.Drain` 顺序缺陷）。
- `delivery.Ack(ctx)` / `delivery.Nack(ctx, requeue)` 为幂等一次性状态机（`atomic.Bool` 防双调）；若 handler **panic 或返回 error 且未显式 Ack/Nack**，框架必须在 `defer` 中执行 `recover()` 并**强制调用 `wm.Nack()`**（或投递 DLQ 后 Ack），严禁消息静默丢失。
- `watermill-sql` 桥接允许业务在 `database/sql` 同事务内写入消息，为 Stage 2 `kit/outbox` 提供兼容路径。

#### 3.2.2 `contrib/broker/kafka`：纯 Go `franz-go` 高吞吐适配器（`REQ-V2-S1-003`）

```go
package kafkabroker

import (
	"context"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/twmb/franz-go/pkg/kgo"
)

type Option func(*config) error

func WithName(name string) Option
func WithBrokers(brokers ...string) Option
func WithClientOptions(opts ...kgo.Opt) Option // 完整透传 SASL/TLS/压缩/分区策略
func WithProducerClient(cl *kgo.Client) Option
func WithConsumerGroup(group string) Option
func WithMaxInFlight(n int) Option // 默认 64，满足 P7 有界并发
func WithDLQTopic(topic string) Option
func WithLogger(l *slog.Logger) Option

type Broker struct{ /* unexported fields */ }

func New(opts ...Option) (*Broker, error)
func (b *Broker) Name() string
func (b *Broker) Role() host.TransportRole
func (b *Broker) Bind(ctx context.Context) (host.EndpointAddr, error)
func (b *Broker) Serve(ctx context.Context) error
func (b *Broker) Drain(ctx context.Context) error
func (b *Broker) Client() *kgo.Client // 原生逃生舱
func (b *Broker) Publish(ctx context.Context, msg spi.Message) error
func (b *Broker) Subscribe(ctx context.Context, topic string, fn func(context.Context, spi.Message) error) error
func (b *Broker) SubscribeDelivery(ctx context.Context, topic string, fn func(context.Context, spi.Delivery) error, opts ...spi.SubscribeOption) error
func (b *Broker) AsWorkerTransport() host.Transport
func (b *Broker) Health(ctx context.Context) error
func (b *Broker) OnStop(ctx context.Context) error
```

**关键语义**：
- 零 CGO（基于 `twmb/franz-go`）；默认禁用自动提交 offset（`kgo.DisableAutoCommit()`），仅在 `Delivery.Ack(ctx)` 后按分区有序标记待提交 offset，避免乱序提交造成丢消息。
- 按分区键（`msg.Key`）有序处理；单消费组并发数受 `WithMaxInFlight` / `spi.WithConcurrency` 硬上限约束。
- 生产者关闭时执行 `Flush(ctx)` 与 `Close()`，共享 `host` 停机截止时间。

#### 3.2.3 `contrib/config/koanf`：20+ 配置源万能桥（`REQ-V2-S1-004`）

```go
package koanfconfig

import (
	"context"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/knadh/koanf/v2"
)

// ProviderFactory 创建受控的 Koanf Provider 与对应 Parser；禁止传入共享全局 koanf.New 实例。
type ProviderFactory func(ctx context.Context) (koanf.Provider, koanf.Parser, error)

// Provider 与 Factory 二选一。Factory 在首次使用时接收 context，同一 Source 内复用。
type ProviderPair struct {
	Provider koanf.Provider
	Parser koanf.Parser
	Factory ProviderFactory
}

type Option func(*config) error

func WithName(name string) Option
func WithDelim(delim string) Option // 默认 "."
func WithProvider(p koanf.Provider, parser koanf.Parser) Option
func WithProviders(pairs ...ProviderPair) Option // 按声明顺序叠加合并
func WithWatch(enabled bool) Option
func WithMaxBytes(n int64) Option // 默认 4 MiB
func WithOnError(fn func(error)) Option

type Source struct{ /* unexported fields */ }

func New(opts ...Option) (*Source, error)
func (s *Source) Name() string
func (s *Source) OnStart(ctx context.Context) error
func (s *Source) OnStop(ctx context.Context) error
func (s *Source) Health(ctx context.Context) error
func (s *Source) Load(ctx context.Context) (spi.ConfigEvent, error)
func (s *Source) Watch(ctx context.Context) (<-chan spi.ConfigEvent, error)
```

**关键语义**：
- 每次 `Load` / 重载创建局部 `koanf.New(delim)` 实例，严禁包级全局 `var k = koanf.New(".")`（符合 `GGO003` / `P2`）。
- 导出快照统一编码为规范 `spi.FormatJSON` 并附带单调递增版本号或内容 SHA-256 摘要，避免无实质变化的抖动推送。
- **Watch 生命周期安全**：部分第三方 Koanf provider 的 `Watch(cb)` 不接收 `context.Context`。本适配器必须：① 在 `ctx.Done()` 时立即停止向 `out` channel 投递并释放本地回调引用（防止写已关闭 channel panic）；② 若 provider 实现 `io.Closer` / `Unwatch() error`，在退出时强制调用；③ 文档明示底层 provider 若自身阻塞，须经 `WithOnError` 上报且不阻塞 `Host.Run` 停机退出。

#### 3.2.4 `contrib/config/k8s`：零 `client-go` 的 ConfigMap/Secret 监听源（`REQ-V2-S1-005`）

```go
package k8sconfig

import (
	"context"

	"github.com/RunningShrimp/ggo/core/spi"
)

type Option func(*config) error

func WithName(name string) Option
func WithMountDir(dir string) Option       // 如 "/etc/config/app"
func WithFile(relPath string) Option       // 如 "config.json" 或 "config.yaml"
func WithFormat(f spi.ConfigFormat) Option // 默认按扩展名推断
func WithMaxBytes(n int64) Option          // 默认 4 MiB
func WithDebounce(d time.Duration) Option  // 默认 150ms
func WithOnError(fn func(error)) Option

type Source struct{ /* unexported fields */ }

func New(opts ...Option) (*Source, error)
func (s *Source) Name() string
func (s *Source) OnStart(ctx context.Context) error
func (s *Source) OnStop(ctx context.Context) error
func (s *Source) Health(ctx context.Context) error
func (s *Source) Load(ctx context.Context) (spi.ConfigEvent, error)
func (s *Source) Watch(ctx context.Context) (<-chan spi.ConfigEvent, error)
```

**关键语义**：
- **零 `k8s.io/client-go` 依赖**，仅使用 Go 标准库 + `github.com/fsnotify/fsnotify`，将依赖体积与 CVE 攻击面压到最低。
- **原子 `..data` 符号链接轮转处理**：kubelet 更新挂载卷时依次创建新时间戳目录、更新临时链接 `..data_tmp`、原子 `rename` 覆盖 `..data`。本适配器监听 **挂载目录本身**（而非单一文件 inode），仅响应 `..data`（或无 `..data` 测试目录中的目标文件）的 `Create`/`Rename`/`Write` 事件，并在 `debounce` 窗口后解析 `filepath.EvalSymlinks` 目标目录，再通过 `os.OpenRoot(mountDir)`（注意符号链接逃逸校验仅允许指向 `mountDir` 内部时间戳子目录）一次性读取完整快照并校验 SHA-256 去重。

#### 3.2.5 `contrib/registry/etcd`：`etcd/clientv3` 租约注册与发现（`REQ-V2-S1-006`）

```go
package etcdregistry

import (
	"context"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	clientv3 "go.etcd.io/etcd/client/v3"
)

type Option func(*config) error

func WithName(name string) Option
func WithNamespace(ns string) Option       // Key 前缀：/ggo/services/<ns>/<service>/<instanceID>
func WithEndpoints(eps ...string) Option
func WithClient(cl *clientv3.Client) Option // 允许复用或注入 TLS/mTLS 配置客户端
func WithClientConfig(cfg clientv3.Config) Option
func WithLeaseTTL(d time.Duration) Option   // 默认 10s，最小 2s
func WithInitTimeout(d time.Duration) Option // 默认 5s
func WithLogger(l *slog.Logger) Option

type Registry struct{ /* unexported fields */ }

func New(opts ...Option) (*Registry, error)
func (r *Registry) Client() *clientv3.Client // 原生逃生舱
func (r *Registry) Register(ctx context.Context, inst spi.ServiceInstance) error
func (r *Registry) Deregister(ctx context.Context, inst spi.ServiceInstance) error
func (r *Registry) Instances(ctx context.Context, service string) ([]spi.ServiceInstance, error)
func (r *Registry) Watch(ctx context.Context, service string) (spi.Watcher, error)
func (r *Registry) OnStart(ctx context.Context) error
func (r *Registry) OnStop(ctx context.Context) error
func (r *Registry) Health(ctx context.Context) error
```

**关键语义**：
- JSON 序列化完整 `spi.ServiceInstance`（含全部 `Endpoints` 与 `Metadata`，不丢失 HTTP+gRPC 双协议端点）。
- `Register` 申请 Lease → `Put` 带 `WithLease` → 启动受 `compCtx` 管控的 `KeepAlive` 协程；若 KeepAlive channel 关闭（租约丢失/网络分区），在退避循环内自动重新申请 Lease 并重新 `Put`，直到 `Deregister` 或 `ctx` 取消。
- `Watch` 采用 **Revision 对齐模式**：先 `Get(prefix)` 拿到 `rev` 作为初始快照，再从 `rev+1` 启动 `clientv3.Watch`，彻底消除监听空窗。

#### 3.2.6 `contrib/resilience/sentinel`：Sentinel 动态流控适配器（`REQ-V2-S1-007`）

```go
package sentinelresilience

import (
	"context"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/alibaba/sentinel-golang/core/flow"
)

type Option func(*config) error

func WithName(name string) Option
func WithRules(rules []*flow.Rule) Option
func WithRuleSource(src spi.ConfigSource) Option // 复用 Nacos/Koanf/K8s 等 ConfigSource 动态热更新规则
func WithDefaultRetryAfter(d time.Duration) Option // 默认 1s
func WithOnError(fn func(error)) Option

type Limiter struct{ /* unexported fields */ }

func New(opts ...Option) (*Limiter, error)
func (l *Limiter) Allow(ctx context.Context, key string) (bool, time.Duration, error)
func (l *Limiter) ReloadRules(rules []*flow.Rule) error
func (l *Limiter) Middleware() spi.Middleware // 跨 HTTP/gRPC/Connect 统一入口
func (l *Limiter) OnStart(ctx context.Context) error
func (l *Limiter) OnStop(ctx context.Context) error
```

**关键语义**：
- 规则加载支持静态 `WithRules` 与任意 `spi.ConfigSource`（如 `contrib/config/nacos`）动态推送；规则 JSON 校验失败保留旧规则并回调 `WithOnError`。
- 触发 Sentinel Block 时：
  - `Allow` 返回 `(false, retryAfter, nil)`；
  - `Middleware()` 返回 `*contract.Error`：**`contract.KindRateLimited`**（对应 [core/contract/error.go](../../../core/contract/error.go) 中的权威常量，其 `GRPCCode()` 为 `"RESOURCE_EXHAUSTED"`，`HTTPStatus()` 为 `429`）。

> **常量命名校对说明**：本仓库 `core/contract/error.go` 当前无 `KindResourceExhausted` 常量，权威枚举名为 `contract.KindRateLimited`（HTTP `429` / gRPC `RESOURCE_EXHAUSTED`）。实施时严禁新增重复枚举值。

---

### 3.3 出站客户端治理（`kit/client`，纯标准库 + `core`）（`REQ-V2-S1-008` – `REQ-V2-S1-010`）

#### 3.3.1 `Selector`、`Balancer`（`P2C`/`WRR`）与可诊断 `Filter`

```go
package client

import (
	"context"
	"errors"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
)

// Node 代表可供负载均衡选择的不可变节点视图。
type Node struct {
	Instance spi.ServiceInstance
	Endpoint string // 已选定协议的单一地址（如 "http://10.0.0.1:8080"）
	Weight   float64
	Metadata map[string]string
}

// DoneFunc 回传单次调用结果，驱动 P2C EWMA 延迟与在途计数更新。
type DoneFunc func(latency time.Duration, err error)

// Filter 过滤候选节点列表；返回非空阶段名供诊断信息使用。
type Filter interface {
	Name() string
	Apply(ctx context.Context, nodes []Node) []Node
}

// FilterFunc 适配器，便于组合自定义过滤逻辑。
func NewFilter(name string, fn func(ctx context.Context, nodes []Node) []Node) Filter

// 内置组合过滤器（全部忽略空目标值时透传；非空且零匹配时返回空切片而非静默降级）。
func FilterProtocol(scheme string) Filter   // "http" | "https" | "grpc" | "h2c"
func FilterVersion(version string) Filter   // exact 或前缀匹配 metadata["version"]
func FilterZone(zone string) Filter         // 匹配 metadata["zone"] / Cluster
func FilterSwimlane(lane string) Filter     // 严格匹配 metadata["swimlane"]；未传泳道时默认排除隔离泳道（可通过 WithSwimlaneFallback 显式开启基线回退）
func FilterCanary(label, value string) Filter

// FilterTrace 记录过滤链路中每一阶段的输入/输出数量。
type FilterTrace struct {
	Stage  string
	Before int
	After  int
}

// ErrNoMatchingInstances 结构化诊断错误，可通过 errors.As 提取各阶段丢弃明细。
type ErrNoMatchingInstances struct {
	Service        string
	TotalDiscovered int
	Stages         []FilterTrace
	ActiveLabels   map[string]string // 当前请求携带的 version/zone/swimlane 等过滤标签
}
func (e *ErrNoMatchingInstances) Error() string

// Balancer 从非空候选切片中选出一个节点并返回回调。
type Balancer interface {
	Name() string
	Pick(ctx context.Context, nodes []Node) (Node, DoneFunc, error)
}

func NewP2CBalancer() Balancer // Power of Two Random Choices + EWMA 延迟 + inflight 惩罚
func NewWRRBalancer() Balancer // Nginx 平滑加权轮询（Smooth Weighted Round-Robin）

type SelectorOption func(*selectorCfg) error

func WithBalancer(b Balancer) SelectorOption
func WithFilters(fs ...Filter) SelectorOption
func WithProtocol(scheme string) SelectorOption
func WithInitialTimeout(d time.Duration) SelectorOption // 默认 3s
func WithOnWatchError(fn func(error)) SelectorOption

// Selector 封装服务发现缓存、Watcher 生命周期与负载均衡选择，安全并发只读快照。
type Selector struct{ /* unexported fields */ }

func WithDiscovery(disc spi.Discovery) SelectorOption
func WithSwimlaneFallback(lane string) SelectorOption
func NewSelector(opts ...SelectorOption) (*Selector, error)
func (s *Selector) Select(ctx context.Context, service string, extraFilters ...Filter) (Node, DoneFunc, error)
func (s *Selector) Snapshot(ctx context.Context, service string) ([]Node, error)
func (s *Selector) Close() error // 停止所有内部 Watcher goroutine，满足 P7
```

**并发与泳道语义**：
- 节点列表存储在 `atomic.Pointer[[]Node]` 不可变快照中，热路径 `Select` 无锁读取。
- `Watcher` 启动采用懒加载 + `sync.Once` 建链，绑定 `Selector` 的内部 `ctx`；`Close()` 取消 `ctx` 并等待全部 watcher goroutine 退出。
- **泳道隔离默认安全（Fail-Closed）**：当请求携带 `swimlane=gray-a` 且集群不存在 `gray-a` 实例时，默认返回 `*ErrNoMatchingInstances`（包含 `ActiveLabels["swimlane"]="gray-a"` 及各阶段数量变化），**禁止静默吞错或把灰度流量意外打到未知环境**；如需回退到基线环境，调用方必须显式挂载 `WithSwimlaneFallback("base")` 过滤器并记录告警计数。

#### 3.3.2 `OutboundClient`：按服务熔断、重试预算与截止时间预算

> **零跨 `kit` 依赖设计**：因 `scripts/ci_local.sh` 禁止 `kit/client` 导入 `kit/resilience`，`kit/client` 定义最小接口 `Breaker` / `BreakerFactory`（允许外部注入包装了 `resilience.CircuitBreaker` 的适配器）并内置零外部依赖的轻量默认熔断状态机与滑动窗口重试预算（默认重试 token 比例上限 `20%`，最小并发保底 `10`）。

```go
// Breaker 最小熔断接口（兼容 kit/resilience.CircuitBreaker 零胶水包装）。
type Breaker interface {
	Execute(ctx context.Context, fn func(context.Context) error) error
}

type OutboundOption func(*outboundCfg) error

func WithSelector(s *Selector) OutboundOption
func WithBaseTransport(rt http.RoundTripper) OutboundOption
func WithBreakerFactory(fn func(service string) Breaker) OutboundOption
func WithRetryBudget(ratio float64, minRetriesPerSec int) OutboundOption // 默认 ratio=0.2, min=10
func WithMaxAttempts(n int) OutboundOption                                // 默认 1（显式 Opt-in 重试，幂等方法限定）
func WithAttemptTimeout(d time.Duration) OutboundOption                   // 单次尝试超时
func WithMinRemainingBudget(d time.Duration) OutboundOption               // 默认 5ms，低于阈值立即快速失败
func WithMaxRetryAfter(d time.Duration) OutboundOption                    // 尊重服务端 Retry-After 的上限，默认 5s
func WithIdempotentMethods(methods ...string) OutboundOption              // 默认 GET/HEAD/OPTIONS/PUT/DELETE
func WithPropagator(p Propagator) OutboundOption                          // 默认 W3CTraceBaggagePropagator

type OutboundClient struct{ /* unexported fields */ }

func NewOutboundClient(opts ...OutboundOption) (*OutboundClient, error)
func (c *OutboundClient) RoundTrip(req *http.Request) (*http.Response, error)
func (c *OutboundClient) HTTPClient() *http.Client
func (c *OutboundClient) Close() error
```

**防重试风暴不变量**：
1. **单次尝试与总预算分离**：每次重试前检查 `time.Until(deadline) >= minRemainingBudget`；若 `Retry-After` 等待时间超过剩余截止时间或 `maxRetryAfter`，立即放弃重试并返回原始 429/503 响应。
2. **重试预算门控（Retry Budget）**：按服务统计窗口内请求数与重试数；只有重试 token 充足且方法幂等（或显式携带 `Idempotency-Key`）且 `req.Body == nil || req.GetBody != nil` 时才允许重试。
3. **熔断层级位于重试内层 vs 外层明确固定**：按服务级熔断器放在**整个逻辑调用外层**（防 `3次重试 × N个并发` 瞬间击穿半开探测），仅对可重试瞬时错误（502/503/504、连接重置）计入熔断；`ErrCircuitOpen` 与 `ErrNoMatchingInstances` **绝不触发重试**。

#### 3.3.3 W3C `traceparent` 与 `baggage` 跨传输透传

```go
// Propagator 在统一 map[string]string 载体上注入/提取 W3C traceparent 与 baggage。
type Propagator interface {
	Inject(ctx context.Context, carrier map[string]string)
	Extract(ctx context.Context, carrier map[string]string) context.Context
}

type W3CTraceBaggagePropagator struct{}

// 预定义 baggage 键名（跨 HTTP/gRPC/Connect/MQ 一致）。
const (
	BaggageKeySwimlane = "ggo.swimlane"
	BaggageKeyTenant   = "ggo.tenant"
	BaggageKeyCanary   = "ggo.canary"
)

func ContextWithBaggage(ctx context.Context, kv map[string]string) context.Context
func BaggageFromContext(ctx context.Context) map[string]string
func SwimlaneFromContext(ctx context.Context) string

// HTTPHeaderCarrier / MessageCarrier 适配器零拷贝复用标准库类型。
func InjectHTTP(ctx context.Context, h http.Header)
func ExtractHTTP(ctx context.Context, h http.Header) context.Context
func InjectMessage(ctx context.Context, msg *spi.Message)
func ExtractMessage(ctx context.Context, msg spi.Message) context.Context
```

同时规定：`baggage` 仅透传白名单键且单条总长度限制 `<= 1024 B`、键数 `<= 16`（防止恶意/失控 header 放大内存与下游开销，`P7`/`P8`）。

#### 3.3.4 `GRPCResolverBuilder`（纯标准库桥接契约 + `contrib/transport/grpc` 薄实现）

因 `kit/client` 禁止依赖 `google.golang.org/grpc`，`GRPCResolverBuilder` 在 `kit/client` 中以零第三方依赖的快照订阅接口形态存在：

```go
// kit/client
type GRPCResolverTarget struct {
	Scheme    string // 默认 "ggo"
	Service   string
	Protocol  string // 默认 "grpc"
	Filters   []Filter
}

// GRPCResolverBuilder 将 Selector / Discovery 暴露为协议无关的解析器订阅工厂，
// 供 contrib/transport/grpc 适配为 google.golang.org/grpc/resolver.Builder。
type GRPCResolverBuilder struct{ /* unexported fields */ }

func WithResolverTarget(target GRPCResolverTarget) ResolverOption
func WithResolverSelector(sel *Selector) ResolverOption
func NewGRPCResolverBuilder(opts ...ResolverOption) (*GRPCResolverBuilder, error)
func (b *GRPCResolverBuilder) Scheme() string
func (b *GRPCResolverBuilder) Resolve(ctx context.Context, service string) ([]Node, error)
func (b *GRPCResolverBuilder) Subscribe(ctx context.Context, service string, onUpdate func([]Node), onError func(error)) error
```

在 `contrib/transport/grpc` 中仅需新增 ~40 行 `NewResolverBuilder(b *client.GRPCResolverBuilder) resolver.Builder`，将 `[]client.Node` 映射为 `[]resolver.Address`（携带 `Metadata` 属性供 gRPC Balancer 消费）。

---

### 3.4 零魔法企业级接入与脚手架（`REQ-V2-S1-011` – `REQ-V2-S1-013`）

#### 3.4.1 `kit/defaults.EnterpriseSuite` 与跨 `kit` 依赖约束裁决

由于 `scripts/ci_local.sh` 明确强制 **零跨 `kit` 依赖** 且 `kit/go.mod` **零第三方依赖**，本规格透明记录以下两项方案并推荐 **方案 A**：

- **方案 A（推荐，零破例）**：
  - `kit/defaults` 仅依赖 `core/` + 标准库，提供 `EnterpriseSuite(opts ...Option) (host.Suite, error)`，通过 `core` 契约插槽接收具体组件：`WithAuthenticator(contract.Authenticator)`、`WithLimiter(spi.Limiter)`、`WithTraceExtractor(spi.TraceExtractor)`、`WithMiddleware(...spi.Middleware)`、`WithAdminTransport(host.Transport)`、`WithLogger(*slog.Logger)`、`WithReadinessGate()`、`WithShutdownTimeout(time.Duration)`，内置默认安全超时（`ReadHeaderTimeout: 5s`、`WriteTimeout: 30s`、`DrainDelay: 3s`、`ShutdownTimeout: 30s`）与统一失败关闭配置。
  - 可选独立模块 `contrib/defaults`（独立 `go.mod`，位于 `contrib/` 下）提供一个 50 行便利函数 `NewEnterpriseHostSuite(opts ...Option)`，内部直接装配 `kit/obs`、`kit/resilience`、`contrib/obs/otel`、`contrib/obs/prom`、`contrib/auth/oidc` 并传入 `defaults.EnterpriseSuite`。
- **方案 B（备选，需宪法修订）**：若负责人未来书面豁免 `kit/defaults` 作为唯一组合根例外并修改 `scripts/ci_local.sh` 白名单，可允许 `kit/defaults` 导入同级 `kit/*`，但**仍绝不允许导入 `contrib/*`**（OTel/Prom/OIDC 仍须外部传入）。

```go
// kit/defaults (方案 A：仅依赖 core + stdlib)
package defaults

type Option func(*suiteCfg) error

func WithServiceName(name string) Option
func WithLogger(l *slog.Logger) Option
func WithAuthenticator(a contract.Authenticator) Option
func WithLimiter(l spi.Limiter) Option
func WithTraceExtractor(fn spi.TraceExtractor) Option
func WithMiddleware(mws ...spi.Middleware) Option
func WithAdminTransport(t host.Transport) Option
func WithReadinessGate() Option
func WithHTTP(register func(*httpx.Server), opts ...httpx.Option) Option
func WithDrainDelay(d time.Duration) Option
func WithShutdownTimeout(d time.Duration) Option
func WithComponents(cs ...host.Component) Option
func WithTransports(ts ...host.Transport) Option

// EnterpriseSuite 返回符合 P7/P8 默认安全基线的 core/host.Suite。
func EnterpriseSuite(opts ...Option) (host.Suite, error)
```

`WithHTTP` 在注册路由前装配鉴权及中间件，保证注册时捕获的 Invoker 有效。`WithReadinessGate` 对接实际的 `Host.Ready`。可选模块采用以下 API。

```go
// contrib/defaults
package defaults

type Option func(*config) error
func WithServiceName(name string) Option
func WithOIDC(opts ...oidc.Option) Option
func WithHTTP(register func(*httpx.Server), opts ...httpx.Option) Option
func WithAdminAddr(addr string) Option
func WithLimiter(opts ...resilience.LimiterOption) Option
func WithTracing(opts ...otelobs.Option) Option
func NewEnterpriseHostSuite(opts ...Option) (host.Suite, error)
```

#### 3.4.2 `kit/config`：`LoadLayered[T]` 与 `(*Dynamic[T]).OnChange`

基于现有 [kit/config/config.go](../../../kit/config/config.go) 增量扩展，保持 `Load[T]`、`Watch[T]`、`Redact[T]` 完全向后兼容：

```go
func WithRoot(dir string) Option
func WithSources(srcs ...spi.ConfigSource) Option

// LoadLayered 按严格低→高优先级合并配置：
// 1. struct tag `default`
// 2. base 配置文件 (WithFile)
// 3. 环境覆盖文件 (base.<env>.ext，WithEnv)
// 4. 远端 spi.ConfigSource (WithSource，若同时传入 WithSources 则按序覆盖)
// 5. 环境变量 (WithEnvPrefix)
// 6. secretfile (经 os.OpenRoot 限域读取，WithSecretRoot)
// 最终执行 Validate() 与 WithValidator 校验。
func LoadLayered[T any](opts ...Option) (*T, error)

// OnChangeFunc 在配置切换时被调用；返回 error 将触发回滚并保留旧快照。
type OnChangeFunc[T any] func(prev, next *T) error

// OnChange 注册热更新回调（支持多次注册），返回注销函数。
// 若回调报错或 panic：记录错误、不推进 version、不更新 atomic.Pointer，
// 并按注册逆序调用已成功回调的回滚补偿（OnChangeRollback 可选，或以 prev 重新调用）。
func (d *Dynamic[T]) OnChange(fn OnChangeFunc[T]) (unsubscribe func())
```

典型内置热更接线配方（写入文档与示例，零跨 `kit` 依赖）：
- `slog.LevelVar` 热更：`dyn.OnChange(func(_, next *AppCfg) error { lvl, err := parseLevel(next.LogLevel); if err != nil { return err }; levelVar.Set(lvl); return nil })`；
- 动态限流阈值更新：在应用组合根通过 `OnChange` 调用 `limiter.ReloadRules(...)` 或原子替换 `spi.Limiter` 引用。
- **文件读取安全加固**：`LoadLayered[T]` 与 `readSecret` 保持一致，对显式 `WithRoot` / `WithSecretRoot` 均通过 `os.OpenRoot` 限域读取。

#### 3.4.3 `cmd/ggo`：`ggo add` 与 `ggo gen adapter`（`REQ-V2-S1-013`）

复用 [cmd/ggo/commands.go](../../../cmd/ggo/commands.go) 的 `embed.FS` 模板体系与严格正则白名单（`P8`）：

| 命令 | 语法与旗标 | 行为与安全约束 |
|---|---|---|
| `ggo add` | `ggo add <contrib> [--root=DIR] [--dry-run]` | 校验 `<contrib>` 在内置 `CATALOG.md` 白名单内（如 `transport/connect`、`broker/kafka`）；输出/写入目标 `go.mod` `require`、可选 `go.work` 登记及一段可读的显式 `main.go` 装配代码片段（含 `GGO008` 选项与 `host.WithSuite` 接线提示）。零魔法、不改写已有业务 AST |
| `ggo gen adapter` | `ggo gen adapter <port> <name> [--root=DIR]` | `<port>` 限定白名单：`config` / `registry` / `tx` / `limiter` / `broker` / `transport`；`<name>` 严格匹配 `^[a-z][a-z0-9_]*$`；在 `contrib/<category>/<name>/` 生成独立 `go.mod`（正确指向当前仓库 `core` 版本）、`<name>.go`（符合 `GGO003`/`GGO008`、`OnStart`/`OnStop`/`Health` 与原生逃生舱注释）、`spitest_test.go`（直接调用对应 `testkit/spitest.Test*`）、`integration_test.go`（`//go:build integration`，带 Podman 测试说明），并执行 `go work use ./contrib/<category>/<name>` |

---

### 3.5 真实 Java/Nacos 互通、Strangler-Fig 迁移与分级目录（`REQ-V2-S1-014` – `REQ-V2-S1-015`）

#### 3.5.1 `examples/interop-nacos-java` 双 Profile 架构

针对当前 [examples/interop-nacos-java/interop_test.go](../../../examples/interop-nacos-java/interop_test.go) 仅运行 `httptest.Server` 模拟器的局限，拆分为双 Profile：

| Profile | Build Tag | 运行依赖 | CI 定位 | 验证内容 |
|---|---|---|---|---|
| **Hermetic CI** | 无（默认） | 零外部进程 | `bash scripts/ci_local.sh` 必跑 | 保留现有全链路协议模拟测试（`TestNacosJavaInteropDrill`），确保离线/无容器环境回归不中断 |
| **Live Interop** | `//go:build interop_live` | rootless `podman` + `compose.interop.yml` | Stage 1 放行与发版前必跑 | 真实 `nacos/nacos-server`（gRPC 9848 + HTTP 8848）+ 轻量 JVM Spring Cloud Alibaba / Dubbo Triple Sidecar + Sentinel 规则动态推送 + W3C `traceparent`/`baggage` 跨 Go↔Java 验证 + 多协议端点（HTTP+gRPC）注册发现 + 真实摘流零失败 |

#### 3.5.2 Gin / Echo / Chi Strangler-Fig 双向迁移蓝图

提供可运行示例配方（`docs/guides/migration-strangler-fig.md`）：
1. **由外向内（Outside-In，`gin.WrapH`）**：既有 Gin/Echo 路由作为主入口，新业务模块用 `core/httpx` 构建并通过 `gin.WrapH(httpxServer)` / `echo.WrapHandler(httpxServer)` 挂载到 `/v2/*`，逐步享受编译期校验、`contract.Error` 与 `GGO004` 静态守卫。
2. **由内向外（Inside-Out，`(*httpx.Server).Mount`）**：`core/httpx` + `core/host` 接管生命周期、TLS/h2c、`/readyz` 与新路由，遗留 Gin/Echo/Chi `http.Handler` 通过 `srv.Mount("/legacy/", legacyRouter, httpx.RequireAuth())` 整块挂载，共享鉴权与停机摘流。

#### 3.5.3 `contrib/CATALOG.md` 三级支持矩阵

新增 `contrib/CATALOG.md`（计划新建）作为适配器生命周期与 `ggo add` 的单一事实源，包含字段：模块路径、实现端口、上游依赖、支持级别、TCK 状态（`spitest`）、Podman 集成状态、维护者：

| 支持级别 | SLA 与准入标准 | Stage 1 归属模块 |
|---|---|---|
| **Core-Maintained** | 全套 `spitest` + 独立 `GOWORK=off` + 同步发版 BOM + 每版本 `govulncheck` | `transport/connect`、`transport/grpc`、`data/pgx`、`obs/otel`、`obs/prom`、`config/yaml`、`config/k8s`、`auth/oidc`、`openapi`、`resilience/redis` |
| **Enterprise-Interop** | 上述全部 + 真实 Podman 异构互通演练（含 Java/Nacos/Kafka/etcd/Sentinel） | `config/nacos`、`registry/nacos`、`registry/etcd`、`resilience/sentinel`、`broker/nats`、`broker/kafka` |
| **Experimental** | 必过 `spitest` + `GOWORK=off`；API 允许在 minor 版本内微调 | `broker/watermill`、`config/koanf`、`defaults`（若独立） |

---

## 4. 受影响文件清单与向后兼容/迁移策略

### 4.1 新增文件 / 模块清单

| 路径 | 类型 | 归属需求 |
|---|---|---|
| `contrib/transport/connect/{go.mod,connect.go,error.go,connect_test.go}` | 新独立模块 | `REQ-V2-S1-001` |
| `contrib/broker/watermill/{go.mod,watermill.go,cloudevents.go,sql_bridge.go,watermill_test.go}` | 新独立模块 | `REQ-V2-S1-002` |
| `contrib/broker/kafka/{go.mod,kafka.go,kafka_test.go,integration_test.go}` | 新独立模块 | `REQ-V2-S1-003` |
| `contrib/config/koanf/{go.mod,koanf.go,koanf_test.go}` | 新独立模块 | `REQ-V2-S1-004` |
| `contrib/config/k8s/{go.mod,k8s.go,k8s_test.go}` | 新独立模块 | `REQ-V2-S1-005` |
| `contrib/registry/etcd/{go.mod,etcd.go,etcd_test.go,integration_test.go}` | 新独立模块 | `REQ-V2-S1-006` |
| `contrib/resilience/sentinel/{go.mod,sentinel.go,sentinel_test.go}` | 新独立模块 | `REQ-V2-S1-007` |
| `kit/client/{selector.go,balancer.go,filter.go,outbound.go,propagator.go,grpc_resolver.go,*_test.go}` | `kit/` 新包 | `REQ-V2-S1-008`–`010` |
| `kit/defaults/{defaults.go,defaults_test.go}` | `kit/` 新包（方案 A） | `REQ-V2-S1-011` |
| `contrib/defaults/{go.mod,defaults.go,defaults_test.go}` | 可选新独立模块（方案 A 装配层） | `REQ-V2-S1-011` |
| `examples/interop-nacos-java/{compose.interop.yml,live_interop_test.go,java-sidecar/}` | Live 互通测试夹具 | `REQ-V2-S1-014` |
| `contrib/CATALOG.md` | 三级支持矩阵 | `REQ-V2-S1-015` |
| `docs/guides/migration-strangler-fig.md` | Gin/Echo/Chi 迁移蓝图 | `REQ-V2-S1-015` |

### 4.2 修改文件清单

| 路径 | 变更内容 |
|---|---|
| `go.work` | 追加上述 7–8 个新 `contrib/*` 模块；核验 `google.golang.org/genproto` replace 与 `etcd/clientv3`、`connectrpc.com/connect`、`grpc` 版本图零冲突 |
| `contrib/transport/grpc/resolver.go` | 新增 ~40 行薄适配器 `NewResolverBuilder(*client.GRPCResolverBuilder) resolver.Builder` |
| `kit/config/config.go` | 增量新增 `LoadLayered[T]`、`WithSources` 与 `(*Dynamic[T]).OnChange`（零破坏既有 API） |
| `cmd/ggo/{main.go,commands.go,templates/adapter/*}` | 新增 `ggo add` 与 `ggo gen adapter` 子命令及模板 |
| `scripts/ci_local.sh` | 确认新增模块被 `go list -m` 自动纳入构建/vet/lint/test/audit/`GOWORK=off` 门禁 |

### 4.3 向后兼容与迁移策略

- **零破坏既有 API**：`kit/config.Load[T]`/`Watch[T]`、`contrib/transport/grpc.New`、`contrib/registry/nacos.New`、`contrib/config/nacos.New` 全部保持原有签名。
- **独立模块与 `go.work`**：`contrib/*/go.mod` 必须移除非发布态相对路径隐患或按 Stage 0 规范同步版本号与 `GOWORK=off` 校验，确保外部消费者执行 `go get github.com/RunningShrimp/ggo/contrib/transport/connect@v1.1.0` 独立可用。
- **`genproto` 版本冲突防范**：由于 `go.work` 顶层已因 `nacos-sdk-go/v2 → tjfoc/gmsm@v1.4.1` 存在 `replace google.golang.org/genproto`，引入 `etcd/clientv3` 后必须在 CI 中同时验证组合工作区（`GOWORK=on`）与单模块（`GOWORK=off`）两套依赖解析结果。

---

## 5. 失效模式与 Review Focus

| # | 失效模式 | 触发场景与危害 | 防御机制 | 锁定测试名 |
|---|---|---|---|---|
| **1** | **泳道 `Filter` 静默丢弃 100% 实例或意外串流** | 请求带 `swimlane=gray-a`，目标服务暂无该泳道实例；若实现误回退到全量节点，灰度流量污染生产；若返回裸 `nil` error，上游报空指针 | 过滤器默认 Fail-Closed 返回 `*ErrNoMatchingInstances`（附每阶段 `Before/After` 计数与 `ActiveLabels`）；仅显式配置 `WithSwimlaneFallback("base")` 才允许回退 | `TestSelectorSwimlaneNoMatchDiagnostic`、`TestSelectorSwimlaneExplicitFallback` |
| **2** | **Retry × Breaker 乘数重试风暴** | 熔断器置于重试循环内层且重试无预算上限时，下游抖动会触发 `N并发 × M重试` 洪峰并打穿 Half-Open 探测 | 按服务熔断器置于逻辑调用外层；窗口重试预算上限（默认 20%）；严格尊重 `Retry-After` 且不超过剩余截止时间；`ErrCircuitOpen`/`ErrNoMatchingInstances` 禁重试 | `TestOutboundRetryBudgetPreventsStorm`、`TestOutboundRespectsRetryAfterAndDeadline`、`TestOutboundBreakerOutsideRetry` |
| **3** | **K8s ConfigMap `..data` 符号链接轮转半读 / 逃逸** | 直接监听文件 inode 会漏事件；轮转瞬间读取可能读到旧目录或截断内容；恶意符号链接可能越出 `mountDir` | 监听目录级 `..data` 事件 + debounce + `EvalSymlinks` 目标校验（限定仍在 `mountDir` 内部）+ `os.OpenRoot` 原子读取并校验 SHA-256 | `TestK8sSourceAtomicSymlinkRotation`、`TestK8sSourceRejectsSymlinkEscape` |
| **4** | **Koanf Watch Goroutine 泄漏与关通道 Panic** | 第三方 provider `Watch(cb)` 不接受 `ctx`；调用方取消 `ctx` 后回调仍触发，若直接写入已关闭 channel 将 panic 并导致服务崩溃 | `sendMu` 互斥锁 + `closed` 标记保护 `emit`；退出时调用 `Unwatch`/`Close`（若支持）并停止引用回调；`goleak` 验证适配器自身零泄漏 | `TestKoanfWatchCancelNoPanicNoLeak` |
| **5** | **Watermill Ack/Nack Panic 导致消息静默丢失** | handler 发生 panic 或早退忘记调用 `Ack`/`Nack`，导致底层 broker 既未重投也未进 DLQ | `Delivery` 一次性原子状态机；外层 `defer recover()` 若发现 `!settled`，强制执行 `Nack()`（或发 DLQ 后 `Ack()`）并记录堆栈日志 | `TestWatermillHandlerPanicTriggersNack`、`TestWatermillDeliveryDoubleAckIdempotent` |
| **6** | **`Dynamic[T].OnChange` 部分生效导致状态撕裂** | 注册 2 个回调（`A` 改 `slog.LevelVar` 成功，`B` 校验限流规则失败）；若不回滚，`cur` 仍是旧值而 `A` 已生效，配置与运行时行为永久不一致 | `handle` 持有 `d.mu` 顺序执行回调；任一回调报错/panic 时，按逆序以 `prev` 重新调用已成功回调（补偿回滚），不更新 `d.version` 与 `d.cur` | `TestDynamicOnChangeRollbackOnError`、`TestDynamicOnChangeRollbackOnPanic` |
| **7** | **etcd Lease 静默过期导致服务摘除** | 网络瞬断导致 `KeepAlive` channel 关闭，实例在 etcd 中被 TTL 删除，服务进程却仍健康接流 | 监控 `KeepAlive` 关闭事件，立即进入带退避重连循环重新 `Grant` + `Put`；连续失败超过阈值使 `Health()` 报不健康，联动 `/readyz` | `TestEtcdRegistryKeepAliveRecovery` |
| **8** | **ConnectRPC 非法 `GGO004` 豁免与内部错误泄漏** | 新增 RPC 方法忘配 `ProcedurePolicy` 却挂在 `Mount` 下，或 `protovalidate` / 下游 SQL 错误原文直接回传给客户端 | `authInterceptor` 对未登记 procedure 默认返回 `PermissionDenied`；`ToConnectError` 对 `!Kind().Public()` 强制抹除原始消息仅返回 `"internal server error"` | `TestConnectAuthPolicyUnsetFailClosed`、`TestConnectErrorSanitizesInternal` |

---

## 6. 任务拆解与验证计划（DoD：`S1-T1` – `S1-T12`）

| 任务 ID | 任务内容 | 对应需求 | 验收测试 / 验证命令 |
|---|---|---|---|
| `S1-T1` | 创建 `contrib/transport/connect`（`Mount` + `Authenticator` + `Error` detail + `protovalidate` Hook + `spi.Middleware`） | `REQ-V2-S1-001` | `GOWORK=off go test -C contrib/transport/connect -race ./...`（含单端口 HTTP+Connect+gRPC+gRPC-Web 互通测试、`TestConnectAuthPolicyUnsetFailClosed`、`TestConnectErrorSanitizesInternal`） |
| `S1-T2` | 创建 `contrib/broker/watermill`（CloudEvents v1.0 Binary-Mode + `watermill-sql` 桥 + `NewWorkerTransport`） | `REQ-V2-S1-002` | `TestBroker`（`spitest`）、`TestWatermillCloudEventsRoundTrip`、`TestWatermillHandlerPanicTriggersNack`、`TestWatermillDeliveryDoubleAckIdempotent` |
| `S1-T3` | 创建 `contrib/broker/kafka`（`franz-go` + 显式 Ack offset 提交 + `Client()`） | `REQ-V2-S1-003` | `TestBroker`（`spitest`）、`TestKafkaOrderedAckCommit`、Podman 集成：`go test -tags=integration -race ./contrib/broker/kafka/...` |
| `S1-T4` | 创建 `contrib/config/koanf`（无全局实例 + `WithWatch` + 安全取消） | `REQ-V2-S1-004` | `TestConfigSource`（`spitest`）、`TestKoanfWatchCancelNoPanicNoLeak` |
| `S1-T5` | 创建 `contrib/config/k8s`（`fsnotify` + `..data` 轮转 + `os.OpenRoot`） | `REQ-V2-S1-005` | `TestConfigSource`（`spitest`）、`TestK8sSourceAtomicSymlinkRotation`、`TestK8sSourceRejectsSymlinkEscape` |
| `S1-T6` | 创建 `contrib/registry/etcd`（Lease KeepAlive 重建 + Revision Watch + `Client()`） | `REQ-V2-S1-006` | `TestRegistryDiscovery`（`spitest`）、`TestEtcdRegistryKeepAliveRecovery`、Podman 集成：`-tags=integration` |
| `S1-T7` | 创建 `contrib/resilience/sentinel`（动态规则加载 → `contract.KindRateLimited`） | `REQ-V2-S1-007` | `TestLimiter`（`spitest`）、`TestSentinelRuleReloadRetainsOldOnInvalid`、`TestSentinelMapsToKindRateLimited429` |
| `S1-T8` | 创建 `kit/client`（`Selector`、`P2C`/`WRR`、`Filter`、`ErrNoMatchingInstances`、`OutboundClient`、W3C `Propagator`、`GRPCResolverBuilder`）+ `contrib/transport/grpc/resolver.go` | `REQ-V2-S1-008`–`010` | `TestSelectorSwimlaneNoMatchDiagnostic`、`TestSelectorP2CPrefersLowerLatency`、`TestSelectorWRRDistribution`、`TestOutboundRetryBudgetPreventsStorm`、`TestOutboundRespectsRetryAfterAndDeadline`、`TestPropagatorRoundTripHTTPGRPCMQ`、`TestGRPCResolverAdapterIntegration` |
| `S1-T9` | 创建 `kit/defaults`（`EnterpriseSuite`，方案 A）与可选 `contrib/defaults`；扩展 `kit/config`（`LoadLayered[T]` + `(*Dynamic[T]).OnChange`） | `REQ-V2-S1-011`–`012` | `TestEnterpriseSuiteDefaultsFailClosed`、`TestConfigLoadLayeredPrecedence`、`TestDynamicOnChangeRollbackOnError`、`TestDynamicOnChangeRollbackOnPanic` |
| `S1-T10` | 在 `cmd/ggo` 实现 `ggo add` 与 `ggo gen adapter` + `templates/adapter/*`；完成 **< 4h 新适配器接入计时演练** | `REQ-V2-S1-013` | `TestCmdAddDryRunAndAllowlist`、`TestCmdGenAdapterPassesSpitest`（生成临时适配器并跑通 `GOWORK=off go test` + `ggo check --mode=audit`） |
| `S1-T11` | 升级 `examples/interop-nacos-java` 增加 `interop_live`（Podman Nacos + JVM Spring Cloud Alibaba / Dubbo Triple Sidecar + Sentinel + W3C + 双协议泳道） | `REQ-V2-S1-014` | 默认离线测试通过；实机/CI 容器环境：`podman compose -f examples/interop-nacos-java/compose.interop.yml up -d && go test -tags=interop_live -race ./examples/interop-nacos-java/...` |
| `S1-T12` | 编写 `contrib/CATALOG.md` 与 `docs/guides/migration-strangler-fig.md`；执行全工作区终验 | `REQ-V2-S1-015` | `bash scripts/ci_local.sh`（全部模块含 `GOWORK=off` 依赖核验、`gofmt`、`vet`、`golangci-lint v2`、`test -race`、`ggo check --mode=audit`、`check_vuln.sh` 全绿） |

### Stage 1 放行硬门禁（DoD）

1. 全部 7 个新增 `contrib/*` 模块逐一通过 `testkit/spitest` 对应契约测试套与 `GOWORK=off` 独立构建/单测。
2. `bash scripts/ci_local.sh` 100% 通过，且 **`kit/` 零跨 `kit` 依赖** 与 **`core/` 零第三方依赖** 检查通过。
3. ConnectRPC 在单端口 `httpx.Server` 上同时通过 Connect HTTP/1.1、gRPC HTTP/2（`h2c`）与 gRPC-Web 互通测试。
4. 双协议（HTTP+gRPC）服务结合 `kit/client.Selector` 完成泳道隔离端到端验证。
5. 真实 Podman Nacos + JVM Sidecar + Sentinel 演练通过（`REQ-V2-S1-014`）。
6. `ggo gen adapter` 端到端演练耗时 **< 4 小时**，生成代码零手工修补即通过 `GGO001`–`GGO009` 与 `spitest`。

---

## 7. 明确不做清单（Explicit Non-Goals）

1. **不在 `contrib/` 中批量铺开 20+ 厂商专用 SDK**：RabbitMQ/SQS/Pulsar/Consul/Vault/S3/TOML 统一经 `contrib/broker/watermill` 与 `contrib/config/koanf` 桥接，避免维护爆炸。
2. **不引入 `k8s.io/client-go`**：`contrib/config/k8s` 只做挂载卷 ConfigMap/Secret 监听，不介入 Kubernetes API Watch/Controller。
3. **不在 `core/` 或 `kit/` 中引入任何第三方依赖**：`kit/client` 不导入 `google.golang.org/grpc` 或 `kit/resilience`；`kit/defaults` 不直接导入 `contrib/*` 或破坏 `kit/` 零跨 `kit` 规则。
4. **不自研协议栈、负载均衡代理或 Dubbo Hessian2 编解码**：跨语言互通收敛在 HTTP/REST、Connect/gRPC/Dubbo Triple 与 CloudEvents。
5. **不在 Stage 1 实施分布式事务与工作流引擎**：`kit/outbox`、`IdempotencyMiddleware`、`spi.Locker`、`contrib/flags/openfeature` 与 `GGO010`–`GGO014` 统一留给 Stage 2。
6. **不引入运行时反射 DI 容器或强绑 `google/wire`**：`ggo add` 与 `EnterpriseSuite` 均输出显式可读的 Go 装配代码。
7. **不在 `kit/client` 中实现复杂东西向 L4/L7 Mesh 控制面**：mTLS 与复杂灰度流量网格交由 Kubernetes Gateway API / Istio Ambient Mesh。
