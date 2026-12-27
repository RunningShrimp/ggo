# Stage 0 设计规格：SPI 跨传输解耦、5 大缺陷修复与 `v1.0.0` GA 冻结

- **状态**：实施中（宪法修订案 A-1 已获批，GA 以全部门禁结果为准）
- **目标版本**：`v1.0.0`（GA 冻结）
- **需求编号范围**：`REQ-V2-S0-001`–`REQ-V2-S0-015`
- **上游依据**：[v1.0 → v2.0 战略演进路线图](../../roadmap-v1-to-v2.md)、[SDD v2 权威符号注册表](README.md)、[架构宪法](../constitution.md)、[v1.0-rc 发布清单](../v1.0-rc-release-checklist.md)
- **基线快照**：`v0.6.0-rc`（19 模块 `go.work`，Go `1.26.0` minimum / `1.27.5` toolchain，容器运行时 `podman`）

> [!NOTE]
> **与源码核对后的 4 处事实修正**（已逐文件确认）：
> 1. **LOC 基线**：当前仓库 `wc -l` 实测非测试 `.go` 为 `core/` **2,800** 行、`kit/` **2,263** 行、`testkit/` **350** 行（`v0.6-rc` 发布清单记载为 `2,774`/`2,298`/`350`）；无论哪种口径，`core/`（≤2,800）与 `testkit/`（≤350）已 **100% 饱和**。
> 2. **`contrib/*/go.mod` 现状**：全部 11 个 `contrib/*/go.mod` **均已**写为 `require github.com/RunningShrimp/ggo/core v0.6.0-rc.2` 并保留本地 `replace github.com/RunningShrimp/ggo/core => ../../[../]core`；当前仍固定 `v0.0.0`（含 `oidc v0.0.0-00010101000000-000000000000`）的是 `examples/go.mod` 与 `examples/interop-nacos-java/go.mod`。
> 3. **`EndpointAddr` 归属包**：权威符号注册表写为 `spi.EndpointAddr.Metadata`，但现行代码定义于 `core/host/transport.go:36`（`type EndpointAddr struct`），而 `core/host` 依赖 `core/spi`。本规格在 `host.EndpointAddr` 上增加 `Metadata map[string]string`，并登记需同步修订 `docs/sdd/v2/README.md` 的注册表条目，避免破坏既有包边界。
> 4. **`WithMaxBodyBytes` 命名冲突**：`core/httpx/router.go:103` 已导出服务器级选项 `func WithMaxBodyBytes(n int64) Option`；Go 同包不可重载，因此按路由体大小限制的 `EndpointOption` 必须命名为 `func MaxBodyBytes(n int64) EndpointOption`（与同文件既有 `Timeout`/`SuccessStatus` 风格一致），并登记需同步修订 `docs/sdd/v2/README.md`。

---

## 1. 目标版本、需求清单（`REQ-V2-S0-001`–`015`）与宪法/LOC 预算影响

### 1.1 目标版本

- **冻结目标**：`v1.0.0` GA。本阶段完成后，`core/{contract,spi,host,httpx}` 公共契约进入 SemVer 1.x 兼容承诺，后续 Stage 1–3 只做向后兼容的增量扩展与新 `contrib/*` 交付。

### 1.2 需求清单（`REQ-V2-S0-001`–`015`）

| 编号 | 需求描述 | 主要模块 | 宪法条款 | 验收锚点 |
|---|---|---|---|---|
| `REQ-V2-S0-001` | 新增传输无关 `contract.Credentials`、`contract.Authenticator`、`contract.HTTPAuthAdapter`、`contract.AuthenticatorToHTTP`，并迁移 `contrib/transport/grpc` 告别伪造 `&http.Request` | `core/contract`、`core/httpx`、`kit/auth`、`contrib/auth/oidc`、`contrib/transport/grpc` | P1, P4, P8 | `TestAuthenticatorGRPCNoHTTPRequest` |
| `REQ-V2-S0-002` | 将 `RequestIDFromContext`/`ContextWithRequestID`、`TraceIDFromContext`/`ContextWithTraceID`、`TenantFromContext`/`ContextWithTenant` 下沉至 `core/contract`，消除 `kit/obs` 与 `kit/jobs` 对 `core/httpx` 的依赖 | `core/contract`、`core/httpx`、`kit/obs`、`kit/jobs` | P1, P9 | `go list -deps ./kit/obs/... ./kit/jobs/...` 无 `core/httpx` |
| `REQ-V2-S0-003` | 在 `core/spi` 引入 Tower 风格 `CallMeta`、`Invoker`、`Middleware` 代数，并在 HTTP/gRPC/MQ/Jobs 边界提供薄桥接 | `core/spi`、`core/httpx`、`contrib/transport/grpc`、`contrib/broker/nats`、`kit/jobs` | P1, P7 | `TestSPIMiddlewareCrossTransportParity` |
| `REQ-V2-S0-004` | 扩展 `spi.Message` 至 CloudEvents v1.0 字段，新增 `spi.Delivery`（`Message`/`Ack`/`Nack`）、`spi.SubscribeOption`（`WithConsumerGroup`/`WithConcurrency`/`WithPrefetch`）、`spi.Locker`/`spi.Lease` 与 `host.EndpointAddr.Metadata` | `core/spi`、`core/host` | P1, P3, P7, P8 | `TestSPICloudEventsAndLeaseContracts` |
| `REQ-V2-S0-005` | 修复 `core/httpx/middleware.go` 中 `requestIDMw` 早于 `preAuthMws`（`otel.Middleware()`）提取 `traceID` 导致根 Span 访问日志与错误响应 `trace_id` 为空的缺陷 | `core/httpx`、`contrib/obs/otel` | P5, P7 | `TestTraceIDPopulatedOnRootSpanLogAndError` |
| `REQ-V2-S0-006` | `kit/obs.AdminServer` 新增 `WithReadinessGate(func() bool)` 联动 `(*host.Host).Ready()`，并在 `examples/cmd/order-svc`（及顺手核查 `examples/cmd/monolith`）补齐 `HealthRunner` 与摘流闸门接线 | `kit/obs`、`examples/cmd/order-svc`、`examples/cmd/monolith` | P4, P7, P8 | `TestAdminReadyzFollowsHostReadyGate` |
| `REQ-V2-S0-007` | 明确并修复 `Host.Run` Phase 5 `RoleWorker.Drain` 先于 Phase 6 `cancelComp()` 的停机死锁契约：引入 `NewWorkerTransport` 独立 `stopCh`，迁移 `OutboxRelay` | `core/host`、`examples/internal/modules/order` | P7 | `TestHostWorkerDrainDoesNotWaitForShutdownTimeout` |
| `REQ-V2-S0-008` | 修复 `contrib/registry/nacos/nacos.go` 仅注册 `endpoints[0]` 缺陷：支持全部 `RoleEntry` 端点注册/反注册与 `host.EndpointAddr.Metadata` 透传 | `core/host`、`contrib/registry/nacos` | P7, P8 | `TestNacosRegistryMultiEndpointRegisterAndDeregister` |
| `REQ-V2-S0-009` | 多模块 `go.mod` 卫生与隔离门禁：清理 `contrib/*/go.mod` 本地 `replace`（改用版本同步 + `go.work` 开发覆盖），清理 `examples*/go.mod` `v0.0.0` 钉死，在 `scripts/ci_local.sh` 新增逐模块 `GOWORK=off` 验证并隔离 `nacos-sdk-go` `genproto` 风险 | `contrib/*/go.mod`、`examples*/go.mod`、`go.work`、`scripts/ci_local.sh` | P1, P9 | `bash scripts/ci_local.sh`（含 `GOWORK=off` 段） |
| `REQ-V2-S0-010` | 增强 `core/httpx` 可扩展性：`WithReadHeaderTimeout`/`WithReadTimeout`/`WithWriteTimeout`（支持 `0`）/`WithIdleTimeout`/`WithTLSConfig`/`WithListener`/`WithH2C`、`(*Server).Mount`、`(*Group).UsePostAuth`、`WithEndpointMeta`/`WithTags`/`WithSummary`/`MaxBodyBytes`、`SSEEvent`/`WriteSSE` | `core/httpx`、`contrib/openapi` | P3, P4, P7, P8 | `TestHTTPXMountAuthAndSSECancel` |
| `REQ-V2-S0-011` | 统一 `kit/auth`（`RequireRole`/`RequirePerm`）与 `kit/resilience`（`write429`/`RateLimit`/`MaxInFlight`）的错误响应编码至 `spi.ErrorCodec` | `kit/auth`、`kit/resilience` | P5, P8 | `TestAuthAndResilienceErrorCodecJSON` |
| `REQ-V2-S0-012` | 提供 Tier-1 通用插槽 `host.NewFuncComponent`、`host.NewWorkerTransport`、`host.Suite`、`host.WithSuite`，并将 `testkit/spitest` 建成 6 套共享契约 TCK（`TestConfigSource`、`TestRegistryDiscovery`、`TestTxManager`、`TestLimiter`、`TestBroker`、`TestComponentLifecycle`） | `core/host`、`testkit/spitest`、`contrib/*` | P3, P7, P9 | 11 个 `contrib/*` 全部挂载对应 `spitest` |
| `REQ-V2-S0-013` | 升级 `contrib/broker/nats` 支持 JetStream 持久化流与 Durable Consumer（实现 `spi.Delivery` + `ConsumerGroup` + `Ack`/`Nack`），并暴露 `(*Broker).Conn()`、`(*Broker).JetStream()` 与 `contrib/resilience/redis` 的 `(*Limiter).Client()` 逃生舱 | `contrib/broker/nats`、`contrib/resilience/redis` | P7, P8, P9 | `TestNATSJetStreamDurableAckNack` |
| `REQ-V2-S0-014` | 明确 3 项 GA 放行阻塞关闭方案：`REQ-SEC-012`（隔离 Linux 性能宿主 `benchstat`）、`REQ-SEC-014`（`violations_per_task` 并行口径准备）、`REQ-ECO-011`（真实 Nacos Server + JVM Spring Cloud Alibaba 联调方案） | `scripts/`、`evals/`、`examples/interop-nacos-java` | P6, P9 | 三份可审计验证报告与脚本就绪 |
| `REQ-V2-S0-015` | 保持全仓库 `P1`–`P9` 铁律零退化：`core/` 零外部依赖零 `unsafe`、`kit/*` 零跨 `kit` 依赖、`GGO001`–`GGO009` 全量 0 违规、`govulncheck` 0 可达 CVE | 全 19+ 模块 | P1–P9 | `bash scripts/ci_local.sh` `LOCAL-CI PASS` |

### 1.3 宪法修订案 A-1 与 LOC 预算增量影响

本阶段保持 [constitution.md](../constitution.md) 全部 `P1`–`P9` 铁律不变，按已获批的修订案 A-1 执行五模块硬上限。以下为三个受影响模块的非测试 Go LOC 估算：

| 模块 | 当前上限 (`v0.6-rc`) | 当前实测 (`wc -l`) | 修订案 A-1 新上限 | Stage 0 预计实测 | Stage 0 增量拆解 |
|---|---:|---:|---:|---:|---|
| `core/` | 2,800 | 2,800 *(清单载 2,774)* | **3,400** *(+600)* | **3,260–3,350** | `contract`（`Credentials`/`Authenticator`/上下文访问器）+110；`spi`（`CallMeta`/`Invoker`/`Middleware`/CloudEvents/`Delivery`/`Locker`/`Lease`）+130；`host`（`FuncComponent`/`WorkerTransport`/`Suite`/`EndpointAddr.Metadata`）+140；`httpx`（TLS/超时/`Mount`/`UsePostAuth`/Meta/SSE/`traceID` 修复）+180 |
| `kit/` | 2,300 | 2,263 *(清单载 2,298)* | **3,300** *(+1,000)* | **2,310–2,360** | `kit/obs` `WithReadinessGate` +15；`kit/auth` `ErrorCodec` + `Authenticate` +30；`kit/resilience` `ErrorCodec` +25；`kit/jobs` 去 `httpx` + `Invoker` 桥 +25（仍为 Stage 1–2 预留约 940 LOC） |
| `testkit/` | 350 | 350 | **950** *(+600)* | **780–860** | 新增 `testkit/spitest` 6 套契约 TCK（+430–510，为 Stage 2 多传输助手预留约 90–170 LOC） |

> **门禁前置条件**：实施 `S0-T1` 前需将修订案 A-1 的书面裁决同步回写 `docs/sdd/constitution.md`；本阶段无需新增 `analyzer/` 与 `cmd/ggo/` 的生产代码，二者上限分别为 1,600 和 2,400 行。

---

## 2. 架构与关键流程 Mermaid 图

### 2.1 依赖解耦与跨传输抽象对比（Before / After）

```mermaid
flowchart TB
    subgraph BEFORE["Stage 0 之前 (v0.6-rc)"]
        B_OBS["kit/obs"] -->|"仅取 RequestID/TraceID"| B_HTTPX["core/httpx"]
        B_JOBS["kit/jobs"] -->|"仅取 RequestID/TraceID"| B_HTTPX
        B_GRPC["contrib/transport/grpc"] -->|"伪造 &http.Request"| B_AUTH["core/contract.AuthVerifier"]
        B_AUTH -->|"绑定 *http.Request"| B_HTTP["net/http"]
        B_NATS["contrib/broker/nats"] -->|"Core NATS at-most-once<br/>私有 Inbox/OutboxStore"| B_SPI["core/spi.Message"]
        B_REG["contrib/registry/nacos"] -->|"仅取 endpoints[0]"| B_HOST["core/host.EndpointAddr"]
    end

    subgraph AFTER["Stage 0 之后 (v1.0.0 GA)"]
        A_CONTRACT["core/contract<br/>Credentials + Authenticator<br/>RequestID / TraceID / Tenant"]
        A_SPI["core/spi<br/>CallMeta / Invoker / Middleware<br/>CloudEvents Message + Delivery<br/>Locker / Lease"]
        A_HOST["core/host<br/>FuncComponent / WorkerTransport<br/>Suite / Ready() / EndpointAddr.Metadata"]
        A_HTTPX["core/httpx<br/>Mount / TLS / h2c / SSE<br/>UsePostAuth / traceID 顺序修复"]
        A_OBS["kit/obs (WithReadinessGate)"]
        A_JOBS["kit/jobs (RoleWorker)"]
        A_GRPC["contrib/transport/grpc"]
        A_NATS["contrib/broker/nats<br/>JetStream + Durable Consumer"]
        A_REG["contrib/registry/nacos<br/>多端点 + Metadata"]

        A_OBS --> A_CONTRACT
        A_OBS --> A_HOST
        A_JOBS --> A_CONTRACT
        A_JOBS --> A_SPI
        A_JOBS --> A_HOST
        A_GRPC --> A_CONTRACT
        A_GRPC --> A_SPI
        A_HTTPX --> A_CONTRACT
        A_HTTPX --> A_SPI
        A_HTTPX --> A_HOST
        A_NATS --> A_SPI
        A_REG --> A_HOST
        A_REG --> A_SPI
    end
```

### 2.2 Host 6 阶段生命周期、摘流闸门与 `RoleWorker.Drain` 无死锁停机时序

```mermaid
sequenceDiagram
    participant K8s as "K8s / LB"
    participant Admin as "obs.AdminServer (/readyz)"
    participant Host as "core/host.Host"
    participant Reg as "spi.Registry (Nacos)"
    participant Entry as "RoleEntry (httpx / grpc)"
    participant Worker as "RoleWorker (WorkerTransport / Jobs / NATS)"

    Note over Host: Phase 1-3: Config -> OnStart -> Bind(所有 EndpointAddr+Metadata) -> Serve(compCtx)
    Host->>Host: Phase 4: HealthRunner.Check() == Ready
    Host->>Host: h.ready.Store(true)
    Host->>Reg: Register(inst with all RoleEntry endpoints)
    K8s->>Admin: GET /readyz
    Admin->>Host: readinessGate() -> h.Ready() == true
    Admin-->>K8s: 200 {"status":"ok","ready":true}

    Note over Host: 收到 SIGTERM / ctx.Done() -> Phase 5 (共享 drainCtx 截止时间)
    Host->>Host: h.ready.Store(false)
    K8s->>Admin: GET /readyz
    Admin->>Host: readinessGate() -> h.Ready() == false
    Admin-->>K8s: 503 {"status":"degraded","ready":false}
    Host->>Reg: Deregister(drainCtx, inst) (全部端点)
    Host->>Host: 等待 drainDelay (可被二次信号跳过)
    Host->>Entry: Drain(drainCtx) (停止新请求，排空在途)
    Entry-->>Host: nil
    Host->>Worker: Drain(drainCtx) (关闭独立 stopCh / stopQueue，不等待 compCtx!)
    Note right of Worker: Serve 监听 stopCh 或 compCtx.Done()<br/>排空在途任务后立即关闭 doneCh
    Worker-->>Host: nil
    Host->>Admin: Drain(drainCtx)
    Admin-->>Host: nil

    Note over Host: Phase 6: stopAndWait
    Host->>Host: cancelComp() (取消 compCtx)
    Host->>Host: 逆序执行 Component.OnStop(drainCtx)
    Host->>Host: 等待 serveWG 全部退出
```

---

## 3. 详细设计与精确 Go 契约

全部新增或修改的导出 `New*` 构造器严格遵循 `GGO008`（可选前导 `context.Context` + `opts ...Option` 返回 `error`）；所有后台 goroutine 遵循 `P7`（退出信号 + `WaitGroup` + `recover()`）；所有安全/鉴权/超时/限流策略遵循 `P8`（Fail-Closed）。

### 3.1 传输无关鉴权与 `contrib/transport/grpc` 迁移（`REQ-V2-S0-001`）

**文件**：`core/contract/auth.go`

```go
package contract

import (
	"context"
	"crypto/tls"
	"net/http"
)

// Credentials is the transport-agnostic authentication input carrier.
type Credentials struct {
	Scheme     string              // e.g. "bearer", "apiKey", "mtls"
	Token      string              // extracted raw credential; never log this field
	Metadata   map[string][]string // canonicalized lower-case keys (HTTP headers / gRPC MD / MQ headers)
	RemoteAddr string
	TLS        *tls.ConnectionState
}

// Authenticator validates transport-agnostic Credentials and returns a Principal.
type Authenticator interface {
	Authenticate(ctx context.Context, creds Credentials) (Principal, error)
}

// HTTPAuthAdapter wraps a legacy AuthVerifier as a transport-agnostic Authenticator.
// Used only during v1.0 migration for third-party verifiers not yet implementing Authenticator.
func HTTPAuthAdapter(v AuthVerifier) Authenticator

// AuthenticatorToHTTP wraps a transport-agnostic Authenticator as an AuthVerifier for httpx.
// It extracts headers, RemoteAddr, TLS, and Authorization/scheme into Credentials without losing metadata.
func AuthenticatorToHTTP(a Authenticator, scheme string) AuthVerifier
```

**迁移约束与 Fail-Closed（`P8`）**：
- `HTTPAuthAdapter(nil)` 与 `AuthenticatorToHTTP(nil, ...)`（含 typed-nil，复用 `contract.IsNil`）均返回 `nil`，由调用方构造期拦截报错，禁止静默放行。
- `Credentials.Get(key string) string`（内部辅助或调用方读取）统一按 `strings.ToLower(key)` 查表；`AuthenticatorToHTTP` 填充 `Metadata` 时将 `http.Header` 键统一转为小写并克隆切片，防止调用方篡改原请求头；若 `scheme == ""` 且存在 `Authorization` 前缀则自动解析小写 `scheme`（如 `"bearer"`），否则保持 `""`。
- `kit/auth.(*APIKeyVerifier)` 新增 `Authenticate(ctx, creds)`，`Verify(ctx, r)` 委托给它（**不**再重复实现 SHA-256 + `subtle.ConstantTimeCompare` 逻辑）。
- `contrib/auth/oidc.(*Verifier)` 新增 `Authenticate(ctx, creds)`，`Verify(ctx, r)` 委托给它（读取 `creds.Metadata["authorization"]` 或 `creds.Token`）。
- `contrib/transport/grpc/grpc.go`：新增 `AuthenticatorAdapter(a contract.Authenticator) Verifier`，直接从 `metadata.MD` 构造 `contract.Credentials`（零 `&http.Request` 分配）；将既有 `HTTPVerifierAdapter` 标记为 `// Deprecated: use AuthenticatorAdapter with contract.Authenticator instead.` 并内部转发给 `contract.HTTPAuthAdapter`。

### 3.2 上下文键下沉至 `core/contract`（`REQ-V2-S0-002`）

**文件**：`core/contract/context.go`（新增，或并入 `principal.go` 控制文件数）

```go
package contract

import "context"

func ContextWithRequestID(ctx context.Context, id string) context.Context
func RequestIDFromContext(ctx context.Context) string

func ContextWithTraceID(ctx context.Context, id string) context.Context
func TraceIDFromContext(ctx context.Context) string

func ContextWithTenant(ctx context.Context, tenant string) context.Context
func TenantFromContext(ctx context.Context) string
```

**行为契约**：
- 三个键使用包私有零尺寸 struct（`requestIDKey{}`、`traceIDKey{}`、`tenantKey{}`），`ctx == nil` 时 `*FromContext` 安全返回 `""`、`ContextWith*` 对空字符串或 `ctx` 直接返回原值（避免无谓 `WithValue` 分配）。
- `TenantFromContext` 读取顺序：显式 `ContextWithTenant` 写入值 → 若未设置则回退 `PrincipalFromContext(ctx)` 的 `p.Tenant`（支持 HTTP/gRPC/MQ/Jobs 统一租户透传）。
- `core/httpx/trace.go` 保留 `RequestIDFromContext`、`TraceIDFromContext` 作为薄转发（标记 `// Deprecated: use contract.RequestIDFromContext / contract.TraceIDFromContext.`）；`RoutePattern` 仍留在 `core/httpx`（HTTP 专有）。
- `kit/obs/obs.go`（L14、L96-100）与 `kit/jobs/jobs.go`（L15、L130-134）改引 `core/contract`，**彻底移除 `core/httpx` import**。
- `contrib/obs/otel/otel.go` 仍需 `httpx.RoutePattern`（HTTP 中间件专有），不在移除范围。

### 3.3 Tower 风格跨传输中间件代数（`REQ-V2-S0-003`）

**文件**：`core/spi/invoke.go`

```go
package spi

import (
	"context"

	"github.com/RunningShrimp/ggo/core/contract"
)

// CallMeta carries transport-neutral invocation metadata across HTTP, gRPC, Connect, MQ, and Jobs.
type CallMeta struct {
	Transport      string            // "http", "grpc", "connect", "mq", "job"
	Operation      string            // low-cardinality route pattern, full gRPC method, topic, or job type
	Metadata       map[string]string // request/message headers (lowercase keys)
	Principal      contract.Principal
	HasPrincipal   bool
	IdempotencyKey string
	TraceParent    string
}

// Invoker represents a unified transport-agnostic handler invocation.
type Invoker func(ctx context.Context, meta *CallMeta, req any) (any, error)

// Middleware decorates an Invoker (Tower Layer equivalent).
type Middleware func(next Invoker) Invoker

// Chain composes middlewares in registration order: mws[0] runs outermost.
func Chain(base Invoker, mws ...Middleware) Invoker
```

**薄桥接边界**：
- `Chain` 忽略 `nil` 还是 fail-closed？遵循 `P3`/`P8`：`Chain` 在运行期不静默吞 `nil`，若某中间件为 `nil` 由各传输构造选项（如 `WithInvokerMiddleware`）在启动期返回 `error`。
- `core/httpx`：在 `typed` 与 `Raw` 分发边界可挂载 `WithInvokerMiddleware(mws ...spi.Middleware)`（`req` 为绑定后的 `Req` 或 `*http.Request`）。
- `contrib/transport/grpc`：提供 `UnaryInvokerMiddleware(mws ...spi.Middleware) grpc.UnaryServerInterceptor`，填充 `Transport: "grpc"`, `Operation: info.FullMethod`。
- `contrib/broker/nats` 与 `kit/jobs`：分别在消费/执行单条消息或任务前构造 `CallMeta`（`Transport: "mq"` / `"job"`），支持 `WithInvokerMiddleware(mws ...spi.Middleware)`。
- **不强制替换**既有 `httpx.Middleware`、`grpc.UnaryServerInterceptor`，保证零破坏迁移。

### 3.4 CloudEvents v1.0 `spi.Message`、`spi.Delivery`、`spi.Locker` 与 `host.EndpointAddr.Metadata`（`REQ-V2-S0-004`）

**文件**：`core/spi/spi.go`、`core/spi/lock.go`、`core/host/transport.go`

```go
// core/spi/spi.go — 向后兼容扩展（保留既有 Topic, Key, IdempotencyKey, Headers, Payload 字段名与类型）
type Message struct {
	// CloudEvents v1.0 core attributes (optional on legacy publishers; auto-filled by adapters if empty)
	ID             string
	Source         string
	Type           string
	Subject        string
	Time           time.Time
	ContentType    string
	TraceParent    string
	// Existing fields (preserved for v0.6 compatibility)
	Topic          string
	Key            string
	IdempotencyKey string
	Headers        map[string]string
	Payload        []byte
}

// Delivery wraps an incoming message with explicit settlement semantics.
type Delivery interface {
	Message() Message
	Ack(ctx context.Context) error
	Nack(ctx context.Context, requeue bool) error
}

// SubscribeOption configures consumer group, bounded concurrency, and prefetch depth.
type SubscribeOption func(*SubscribeOptions) error

type SubscribeOptions struct {
	ConsumerGroup string
	Concurrency   int // default 1; must be >= 1
	Prefetch      int // default 16; must be >= 1
}

func WithConsumerGroup(group string) SubscribeOption
func WithConcurrency(n int) SubscribeOption
func WithPrefetch(n int) SubscribeOption

// DeliverySubscriber is implemented by brokers supporting explicit Ack/Nack (e.g. NATS JetStream).
type DeliverySubscriber interface {
	SubscribeDelivery(ctx context.Context, topic string, fn func(ctx context.Context, d Delivery) error, opts ...SubscribeOption) error
}

// core/spi/lock.go — 分布式锁端口（含单调递增 Fencing Token）
type Lease interface {
	Token() uint64
	Renew(ctx context.Context) error
	Release(ctx context.Context) error
}

type Locker interface {
	Acquire(ctx context.Context, key string, ttl time.Duration) (Lease, bool, error)
}

// core/host/transport.go — 补齐多协议注册元数据
type EndpointAddr struct {
	Protocol string
	Addr     string
	Metadata map[string]string
}
```

**并发与边界约束（`P7`/`P8`）**：
- `WithConcurrency(n)` 若 `n < 1` 返回 `error`；`WithPrefetch(n)` 若 `n < 1` 返回 `error`；`WithConsumerGroup("")` 返回 `error`。
- `Delivery.Ack` / `Nack` 必须幂等（重复调用返回 `nil` 或确定性 `ErrAlreadySettled`），且受 `ctx` 取消控制。
- `Lease.Token()` 为 fencing token（供下游存储做单调版本校验；Redis 实现可在 Stage 2 结合 `INCR` fencing key，Stage 0 仅冻结契约，不破坏现有 `redislimit.TryLock`）。

### 3.5 五大审计缺陷的精准修复方案（`REQ-V2-S0-005`–`009`）

#### Bug 1：`core/httpx` OTel `traceID` 中间件顺序缺陷（`REQ-V2-S0-005`）

- **根因定位**：`core/httpx/middleware.go:91-118` 中 `basePipeline` 的包裹顺序为 `requestIDMw → accessLogMw → recoverMw → guarded → preAuthMws (含 otel.Middleware()) → dispatch`。`requestIDMw` 在 `otel.Middleware()` 创建根 Span **之前**执行 `s.traceExtractor(r.Context())`；当请求无入站 `Traceparent` 时，`st.traceID` 恒为空字符串 `""`，导致 `accessLogMw` 日志与 `writeError` 响应体均缺失 `trace_id`。
- **最小修复方案**：
  1. 保留 `requestIDMw` 在最外层（保证 panic 与未匹配路由也有 `X-Request-Id`）。
  2. 在 `preAuthMws` **内侧**（`dispatch` 之前）插入极轻 `syncTraceMw`：
     - 若 `s.traceExtractor != nil`，提取当前 `r.Context()` 的 `tid, _ := s.traceExtractor(r.Context())`；
     - 当 `tid != ""` 时写入 `st.traceID = tid`（`st` 为 `requestIDMw` 创建的共享 `*reqState`；同步执行在 handler 之前，无数据竞争），并将 `contract.ContextWithTraceID(r.Context(), tid)` 向下传递；
     - 同时 `requestIDMw` 初始化时同步写入 `contract.ContextWithRequestID`（及若已有 `traceparent`/外层 span 时的 `contract.ContextWithTraceID`）。
  3. **零竞态与回退**：若 panic 发生在 `preAuthMws` 内部（`syncTraceMw` 执行前），`recoverMw` 的日志与错误响应调用 `s.resolveTraceID(r)` 回退读 `st.traceID` → `ParseTraceparent(r.Header.Get("Traceparent"))`。
  4. **基准影响**：`BenchmarkMiddlewareChain` 无额外堆分配（`syncTraceMw` 仅在 `s.traceExtractor != nil && tid != ""` 时更新字段与上下文）。

#### Bug 2：`AdminServer` `/readyz` 未联动 `Host.Ready()` 与 `HealthRunner` 漏传（`REQ-V2-S0-006`）

- **根因定位**：
  - `kit/obs/admin.go:79-89` 仅检查 `c.health.Check(r.Context())`，即使 `Host.Ready()` 已在 Phase 5 置为 `false` 摘流，`/readyz` 仍返回 `200 OK`。
  - `examples/cmd/order-svc/main.go:143-147` 与 `examples/cmd/monolith/main.go:109-113` 构造 `obs.NewAdminServer(...)` 时**均未传入 `obs.WithHealthRunner(hr)`**。
- **精确契约与接线**：
  ```go
  // kit/obs/admin.go
  func WithReadinessGate(fn func() bool) AdminOption {
      return func(c *adminCfg) error {
          if fn == nil {
              return errors.New("obs: nil readiness gate")
          }
          c.readinessGate = fn
          return nil
      }
  }
  ```
  - `/readyz` 处理顺序：**先**查 `c.readinessGate != nil && !c.readinessGate()` → 立即返回 `503 {"status":"draining","ready":false}`（不触发昂贵依赖探针，符合 K8s 摘流语义）；否则执行 `c.health.Check(r.Context())`（若 `c.health != nil`）。
  - 在 `examples/cmd/order-svc/main.go` 与 `examples/cmd/monolith/main.go` 中：
    - 使用 `var hostRef atomic.Pointer[host.Host]`（避免 `admin` 先于 `host.New` 创建的鸡生蛋顺序问题），传入 `obs.WithReadinessGate(func() bool { h := hostRef.Load(); return h != nil && h.Ready() })`；
    - 显式创建 `hr, err := host.NewHealthRunner(host.WithHealthLogger(logger), host.WithHealthComponents(components...))`（注意同时纳入需探测的 `Transport` 或使用 `h.HealthRunner()`，并 `hostRef.Store(h)` 后再调用 `h.Run(ctx)`）。

#### Bug 3：`RoleWorker.Drain` 先于 `cancelComp()` 的停机死锁契约（`REQ-V2-S0-007`）

- **根因定位**：`core/host/host.go:255-269` 在 Phase 5 先依次调用 `RoleEntry`、`RoleWorker`、`RoleAdmin` 的 `Drain(drainCtx)`，**直到 Phase 6 `stopAndWait`**（L322）才调用 `cancelComp()`。任何像 `examples/internal/modules/order/outbox_relay.go:134-156` 那样只在 `Serve(ctx)` 中监听 `<-ctx.Done()` 而 `Drain(ctx)` 却阻塞等待 `<-r.done` 的拉取型 Worker，每次停机必然死锁直至耗尽整个 30s `shutdownTimeout`。
- **契约修复（双保险）**：
  1. **保留 6 阶段顺序不变**：Phase 5 `RoleWorker.Drain` 期间 `compCtx` 必须保持存活，以便 DB/Broker 连接在排空在途任务时不提前断开！
  2. **明文契约（写入 `core/host/transport.go` doc comment）**：`RoleWorker.Drain(ctx)` **必须自主触发本 Worker 退出信号**（例如关闭内部 `stopCh` 或停止队列接收），严禁依赖 `Serve(ctx)` 参数 `ctx.Done()` 才退出；`Serve(ctx)` 必须同时 `select` 监听 `stopCh` 与 `ctx.Done()`。
  3. **提供 `host.NewWorkerTransport`**（见 3.7 节），内部内置幂等 `sync.Once` 关闭的 `stopCh` 与 `doneCh`，从根源消除手写死锁。
  4. **修复 `OutboxRelay`**：`examples/internal/modules/order/outbox_relay.go` 改为使用 `stopCh`（或委托 `host.NewWorkerTransport`）：`Drain` 先关闭 `stopCh`，再 `select` 等待 `<-r.done` 或 `<-ctx.Done()`。

#### Bug 4：`contrib/registry/nacos` 多端点注册与元数据透传（`REQ-V2-S0-008`）

- **根因定位**：
  - `core/host/host.go:180-186` 仅把 `addr.Protocol+"://"+addr.Addr` 拼入 `inst.Endpoints`，丢弃附加协议元数据；
  - `contrib/registry/nacos/nacos.go:400` 与 `459` 仅解析 `endpoints[0]`（`raw := endpoints[0]`），HTTP + gRPC 双协议服务在 `Register` 与 `Deregister` 时丢失第二端点。
- **最小修复方案**：
  1. `core/host/host.go` 在 `len(h.instance.Endpoints) == 0 && t.Role() == RoleEntry && addr.Addr != ""` 时收集全部 `RoleEntry` 端点，若 `addr.Metadata` 非空，按 `"endpoint.<proto>.<key>"` 合并入 `inst.Metadata`（不覆盖用户显式设置的键）。
  2. `contrib/registry/nacos/nacos.go`：
     - 新增 `parseAllEndpoints(endpoints []string) ([]parsedEndpoint, error)`；
     - `Register` 逐个注册全部端点，并在失败时执行**已注册端点的逆序回滚反注册**（P7/P8 原子性语义），防止留下半注册僵尸实例；
     - **命名空间/服务名防碰撞**：主端点（首个或 HTTP）保持 `inst.Name`，若同服务同时存在 HTTP 与 gRPC 端点且端口不同，在 `Metadata["ggo.endpoints"]`（逗号分隔全部 URI）与 `Metadata["protocol"]` 中记录完整映射；若同一 `(service, group, cluster, ip, port)` 出现冲突（例如双协议误配同端口），`buildRegisterParams` 直接返回校验错误（Fail-Closed）；
     - `Deregister` 遍历全部解析出的端点逐个反注册，通过 `errors.Join` 汇总错误（不因首个失败跳过其余端点）。
     - **兼容注意**：若不同协议使用同一 `ServiceName` 但不同端口（Nacos 原生支持同一服务名下不同 `ip:port` 实例），**不得**无区分地把 HTTP 与 gRPC 端点混为两个相同权重的默认实例供 Java HTTP Ribbon/LoadBalancer 盲选——本阶段采用**单主实例 + `Metadata["grpc.port"]` / `Metadata["ggo.endpoints"]`（Spring Cloud Alibaba 兼容约定）**，并当调用方显式配置 `WithRegisterPerProtocolService(true)`（可选选项，默认 `false`）时按 `<name>-<proto>` 独立注册。

#### Bug 5：`contrib/*/go.mod` 发布卫生、`GOWORK=off` 门禁与 `genproto` 隔离（`REQ-V2-S0-009`）

- **现状核查**：
  - 11 个 `contrib/*/go.mod`（以及 `kit/go.mod`、`testkit/go.mod`、`cmd/ggo/go.mod`）当前均含 `replace github.com/RunningShrimp/ggo/core => ../../[../]core`（或 `analyzer`），导致外部消费者直接 `go get` 时若未剥离/处于子模块场景可能触发维护漂移与版本失同步。
  - `examples/go.mod` 与 `examples/interop-nacos-java/go.mod` 仍固定 `v0.0.0` 且含 12/5 条本地 `replace`。
  - `go.work:29` 存在单行 `replace google.golang.org/genproto => google.golang.org/genproto v0.0.0-20261221170044-6871568f69e5`（因 `nacos-sdk-go/v2` → `github.com/tjfoc/gmsm@v1.4.1` 依赖拆分前 `genproto@2019`）。
- **处置方案**：
  1. **发版时统一版本**：制定 `scripts/release_version.sh`（或 Makefile 目标），在打 `v1.0.0` tag 前统一更新全部 `contrib/*/go.mod`、`kit/go.mod`、`testkit/go.mod`、`cmd/ggo/go.mod`、`examples*/go.mod` 的内部模块 `require` 为 `v1.0.0`，并移除 `contrib/*/go.mod` 与 `kit/go.mod`、`testkit/go.mod` 中的本地 `replace` 行（开发期由 `go.work` 解析，未发布版本处理见下文）。
  2. **外部未发布 tag 过渡机制**：在 `v1.0.0` tag 尚未推送到远端前，`GOWORK=off` 构建/测试需要一个临时隔离方案：在 `scripts/ci_local.sh` 新增 `=== dep: GOWORK=off per-module ===` 段——对每个模块在临时目录通过 `go work init` 或临时 `go.mod` 验证“**无 `contrib/*/go.mod` 本地 `replace` 时外部仅靠版本/单向 replace 即可解析**”；`v1.0.0` 正式打标后直接执行裸 `GOWORK=off go build ./...` 与 `go test ./...`（无任何 replace）。
  3. **`genproto` 隔离策略**：验证将 `contrib/config/nacos`、`contrib/registry/nacos` 的 `github.com/tjfoc/gmsm` 通过模块级 `exclude`/`require` 固定后能否消除 `go.work` 的全局 `replace`；若上游 `nacos-sdk-go/v2` 暂无法消除，则将 `genproto` `replace` 严格限定为文档化临时隔离并仅出现在 `go.work`（绝不写入 `core/`、`kit/` 或非 Nacos `contrib/*`），由 `scripts/ci_local.sh` 断言非 Nacos 模块 `GOWORK=off go list -m all` 不包含 `genproto@2019` 或 `tjfoc/gmsm`。

**S0-T12 实测与复验**

- `bash scripts/release_version.sh v1.0.0` 同步内部版本。Go 1.27.5 解析合并依赖图时，即使有 `use` 也可能查询未发布的版本。开发工作区将内部模块的指定版本映射到本地目录。各模块自身的 `go.mod` 不含本地路径。脚本不打标签、不发布。
- `python3 scripts/check_modules.py --standalone` 在临时源码副本中逐模块执行 `GOWORK=off` 和 `-mod=readonly` 构建、测试。仅为未发布的同版本内部模块加入单向映射。CLI 与 MCP 的路由测试会通过 `go/packages` 另行加载示例模块，因此每个模块需要独立的临时 `go.mod`。待各模块版本发布后，以 `python3 scripts/check_modules.py --published` 核验真实依赖解析。
- 两个 Nacos 适配器显式依赖拆分后的 `genproto` 版本，工作区已移除其全局替换。两个示例模块都直接接入 Nacos。其余 15 个模块均检查依赖图，禁止 `genproto@2019` 和 `tjfoc/gmsm`。

### 3.6 `core/httpx` 可扩展性与 `kit/auth`/`kit/resilience` 错误编码统一（`REQ-V2-S0-010`、`REQ-V2-S0-011`）

#### A. `core/httpx` 服务器、挂载、元数据与 SSE 契约

```go
// core/httpx/router.go — Server Option (全部遵循 GGO008)
func WithReadHeaderTimeout(d time.Duration) Option // d < 0 返回 error；0 表示禁用（不推荐，默认 5s）
func WithReadTimeout(d time.Duration) Option       // d < 0 返回 error；默认 15s
func WithWriteTimeout(d time.Duration) Option      // d < 0 返回 error；显式传 0 时禁用以支持 SSE/长流，未设置时维持 s.timeout + 5s
func WithIdleTimeout(d time.Duration) Option       // d < 0 返回 error；默认 60s
func WithTLSConfig(cfg *tls.Config) Option         // cfg == nil 返回 error；非 nil 时 Clone() 防外部篡改
func WithListener(ln net.Listener) Option          // ln == nil 返回 error；Bind 复用该 Listener
func WithH2C(enabled bool) Option                  // true 时使用 Go stdlib net/http.Protocols (HTTP/1 + UnencryptedHTTP2)！零外部 x/net/http2 依赖！

// core/httpx/router.go — 多 Verb 子路由挂载与组级后置鉴权
// Mount mounts an arbitrary multi-verb http.Handler (ConnectRPC, gqlgen, legacy Gin) under prefix.
// Enforces explicit AuthPolicy (opts must declare Public/RequireAuth/RequirePerm), runs basePipeline,
// authGate, and postAuthMws, and strips nothing unless caller chooses http.StripPrefix.
func (s *Server) Mount(prefix string, h http.Handler, opts ...EndpointOption)
func (g *Group) Mount(prefix string, h http.Handler, opts ...EndpointOption)

// UsePostAuth appends post-auth middlewares scoped to this Group and its descendant Groups.
func (g *Group) UsePostAuth(mws ...Middleware)

// core/httpx/router.go — 端点元数据与按路由体大小限制
type EndpointMeta struct {
	// ...既有字段不变...
	Tags         []string
	Summary      string
	MaxBodyBytes int64
	Meta         map[string]any
}

func WithTags(tags ...string) EndpointOption
func WithSummary(summary string) EndpointOption
func WithEndpointMeta(key string, val any) EndpointOption
func MaxBodyBytes(n int64) EndpointOption // 注意：因 Server 级 WithMaxBodyBytes 已存在，此处用 MaxBodyBytes（同 Timeout/SuccessStatus）

// core/httpx/sse.go — 标准库 SSE 流式助手（响应 ctx.Done 取消级联与 Flush 错误）
type SSEEvent struct {
	ID    string
	Event string
	Data  string // 多行自动拆分为多条 "data: " 行，拒绝注入裸 \r/\n 到 ID/Event
	Retry time.Duration
}

// WriteSSE sets text/event-stream headers, disables buffering hints (X-Accel-Buffering: no),
// drains events from src until channel close or ctx.Done(), and returns the first write/flush/ctx error.
func WriteSSE(ctx context.Context, w http.ResponseWriter, src <-chan SSEEvent) error
```

**关键实现约束**：
- `WithH2C(true)`：本仓库要求 Go `1.26.0+`，**直接复用标准库 `http.Protocols`（`SetHTTP1(true)` + `SetUnencryptedHTTP2(true)`）**，严禁引入 `golang.org/x/net/http2/h2c`，守住 `core/` 零外部依赖铁律（`P1`）。
- `(*Server).Mount`：`prefix` 为空、`h == nil` 或 `ep.policy == contract.PolicyUnset` 时在 `Build()` 期 Fail-Closed 报错（`P4`/`P8`）；挂载时使用 `authGate(ep, chainMiddleware(h, s.postAuthMws))` 并注册为无 Method 前缀的 `pattern`（如 `/grpc.Service/`），确保 `POST`/`GET`/`OPTIONS` 等全部 Verb **均不可绕过鉴权与 `MaxBodyBytes`**；在 `Endpoints()` 中以 `Method: "*"` 输出。
- `MaxBodyBytes(n)`：`n <= 0` 返回校验错误；在 `basePipeline` 之后、绑定/Handler 之前用 `http.MaxBytesReader(w, r.Body, n)` 覆写（仅当路由显式指定大于 0 的值时；注意 `basePipeline` 中若路由覆盖更大上限，需避免被全局小上限提前截断——将默认 `MaxBytesReader` 移入 `ep` 执行层，全局 `s.maxBodyBytes` 作为默认回退值，**同时覆盖未匹配路由**）。
- `WriteSSE`：检测 `w` 是否支持 `http.ResponseController.Flush()`，不支持则返回错误；严格拦截 `ID`/`Event` 中的 `\r` 或 `\n` 防止 CRLF 响应注入（`P8`）；每帧写入后立即 `Flush()`，并同时监听 `ctx.Done()`（`P7` 取消级联）。
- `WithTLSConfig`：启用 `mTLS` 时若 `cfg.MinVersion == 0`，默认强制设为 `tls.VersionTLS12`（`P8`）。

#### B. 统一 `kit/auth` 与 `kit/resilience` 的 `spi.ErrorCodec`

- `kit/auth/apikey.go`：新增 `RBACOption`（或 `RequireRoleWithCodec`/`WithRBACErrorCodec` 或包级可传可选参数）——为保持向后兼容，新增 `func RequireRoleCodec(role string, codec spi.ErrorCodec) func(http.Handler) http.Handler` 与 `func RequirePermCodec(perm string, codec spi.ErrorCodec) func(http.Handler) http.Handler`；既有 `RequireRole`/`RequirePerm` 改用默认 JSON 错误编码（符合 `contract.Error` wire 形状：`{"error":{"code","message","request_id","trace_id"}}`），**消除明文 `http.Error`**。
- `kit/resilience/ratelimit.go`：新增 `WithErrorCodec(c spi.ErrorCodec)` 选项（通过 `RateLimitOption` 或 `RateLimitWithOptions(lim, keyFn, opts...)`）以及 `MaxInFlightWithCodec`；既有 `RateLimit` 与 `MaxInFlight` 默认使用统一 JSON `errorWire` 编码器（含 `request_id`/`trace_id` 从 `contract.*FromContext(r.Context())` 读取），**消除 `http.Error("service unavailable", 503)` 明文与手写残缺 JSON**。
- **零跨 `kit` 依赖**：两包均只依赖 `core/contract` 与 `core/spi`。将 HTTP 已有的 JSON 错误编码器移到 `core/spi`，通过 `NewJSONErrorCodec() ErrorCodec` 共用。

### 3.7 Tier-1 通用插槽、`testkit/spitest` 与 NATS JetStream / 逃生舱（`REQ-V2-S0-012`、`REQ-V2-S0-013`）

#### A. `core/host` Tier-1 通用插槽

```go
// core/host/func.go
type FuncComponentOption func(*FuncComponent) error
func WithFuncName(name string) FuncComponentOption // 必填，非空（GGO008）
func WithOnStart(fn func(context.Context) error) FuncComponentOption
func WithOnStop(fn func(context.Context) error) FuncComponentOption
func WithHealth(fn func(context.Context) error) FuncComponentOption
func NewFuncComponent(opts ...FuncComponentOption) (*FuncComponent, error)

// core/host/worker.go
type WorkerOption func(*WorkerTransport) error
func WithWorkerName(name string) WorkerOption // 必填，非空（GGO008）
func WithWorkerRun(fn func(ctx context.Context, stop <-chan struct{}) error) WorkerOption // 必填
func WithDrainTimeout(d time.Duration) WorkerOption // 默认 10s；<= 0 返回 error
func WithWorkerHealth(fn func(context.Context) error) WorkerOption
func NewWorkerTransport(opts ...WorkerOption) (*WorkerTransport, error)

// core/host/suite.go
type Suite []Option
func WithSuite(s Suite) Option // 按顺序展开，拦截 nil Option
```

- `WorkerTransport` 行为保证：
  - `stop` channel 仅在 `Drain` 或 `ctx.Done()` 时由 `sync.Once` 关闭一次；
  - `Serve(ctx)` 用 `recover()` 保护 `run` 回调，退出时关闭 `doneCh`；
  - `Drain(ctx)` 关闭 `stopCh` 后等待 `min(drainTimeout, ctx.Deadline())`，**永不等待 `compCtx.Done()`**。

#### B. `testkit/spitest` 共享契约测试套（6 套 TCK）

包路径：`github.com/RunningShrimp/ggo/testkit/spitest`（仅依赖 `core/` + 标准库，**零外部依赖**）：

`TestTxManager` 的工厂将事务管理器与同一存储的可见性探针配对。探针通过传入的上下文选择事务，测试用独立上下文读取提交结果。

```go
type TxProbe interface {
    Insert(ctx context.Context, key string) error
    Exists(ctx context.Context, key string) (bool, error)
}
```

| 函数签名 | 核心不变量断言 |
|---|---|
| `TestConfigSource(t *testing.T, factory func(t *testing.T) spi.ConfigSource)` | `Name()` 非空；`Load` 返回有效 `Data`/`Format`；取消 `ctx` 后 `Watch` 通道收敛退出且无 goroutine 泄漏 |
| `TestRegistryDiscovery(t *testing.T, factory func(t *testing.T) (spi.Registry, spi.Discovery))` | 单/多端点 `Register` → `Instances` 可见且保留 `Metadata` → `Watch` 接收更新 → `Deregister` 后不可见 → `Watcher.Stop` 幂等 |
| `TestTxManager(t *testing.T, factory func(t *testing.T) (spi.TxManager, TxProbe))` | 正常提交可见；返回错误回滚；**`panic` 触发回滚且不吞 panic**；嵌套 `WithSavepoint(true)` 独立回滚 |
| `TestLimiter(t *testing.T, factory func(t *testing.T) spi.Limiter)` | 突发额度内放行；超额拒绝且 `retryAfter > 0`；多 key 隔离；并发安全（`-race`） |
| `TestBroker(t *testing.T, factory func(t *testing.T) (spi.Publisher, spi.Subscriber))` | 发布/订阅收发一致；`IdempotencyKey`/`TraceParent`/`Headers` 保真；若实现 `spi.DeliverySubscriber`，额外校验 `Ack`/`Nack(requeue=true)` 与 `ConsumerGroup` |
| `TestComponentLifecycle(t *testing.T, factory func(t *testing.T) host.Component)` | `Name()` 非空；`OnStart` → `Health` → `OnStop` 幂等执行；若实现 `host.Transport` 且为 `RoleWorker`，**强制断言**：保持 `compCtx` 未取消的情况下调用 `Drain(drainCtx)` 必须在超时前返回（机械防死锁！） |

#### C. `contrib/broker/nats` JetStream 升级与原生句柄逃生舱

- `contrib/broker/nats`：
  - 新增选项 `WithJetStream(opts ...JetStreamOption)`（启用 `github.com/nats-io/nats.go/jetstream`，随 `nats.go v1.56.0` 内置，**零新增外部依赖**）、`WithStream(name string, subjects ...string) JetStreamOption`、`WithMaxDeliver(n int) JetStreamOption`（默认 5 次，非正数启动报错）。
  - 实现 `spi.DeliverySubscriber`：当配置 JetStream 且 `SubscribeDelivery` 传入 `WithConsumerGroup(group)` 时，创建/绑定持久化 Durable Consumer，`Ack` → `msg.Ack()`，`Nack(ctx, true)` → `msg.Nak()`，`Nack(ctx, false)` → `msg.Term()`；自动写入/提取 CloudEvents `ce-id`/`ce-source`/`ce-type`/`ce-subject`/`ce-time`/`ce-datacontenttype` 与 W3C `traceparent`。
  - 既有 `Subscribe` 保留兼容：启用 JetStream 时经 Durable Consumer 转发并在 handler 返回 `nil` 时 `Ack`、返回错误时依据 `dlqTopic` 选择 `Term`（发 DLQ）或 `Nak`。
  - **逃生舱**：
    - `contrib/broker/nats` 新增 `func (b *Broker) Conn() *nats.Conn`、`func (b *Broker) JetStream() jetstream.JetStream`（未启用 JetStream 或未连接时返回 `nil`）。
    - `contrib/resilience/redis` 新增 `func (l *Limiter) Client() redis.UniversalClient`（未初始化或使用测试桩时返回 `nil`）。

### 3.8 3 项 GA 放行阻塞关闭方案（`REQ-V2-S0-014`）

验收记录见[基准原始样本](../v1.0-ga-perf-report.md)、[历史评测复算](../v1.0-ga-eval-report.md)与[真实互通验收](../v1.0-ga-interop-report.md)。

1. **`REQ-SEC-012`（性能基线复验）**：在负载隔离 Linux CI/基准机（建议固定 CPU 亲和 `taskset -c 0`，禁用超频/CPU 节能）上执行 AB/BA 对比：`go test -run=^$ -bench=. -benchmem -count=10 ./httpx/...` 并以 `python3 scripts/check_perf.py` 校验 `ns/op ratio < 1.10` 且 `allocs/op` 不退化（`53`/`11`/`21` 基准线不劣于基线）；输出归档至 `docs/sdd/v1.0-ga-perf-report.md`。
2. **`REQ-SEC-014`（Eval 违规密度口径补齐）**：在 `evals/summarize.py` 与 `evals/PROTOCOL.md` 中**保留既有 `violation_density`（不改历史数字）**，新增并行报告指标 `violations_per_task`（违规总数 / 任务样本数）及置信区间；在 Stage 0 期间仅完成指标脚本补齐与单测，不在 Stage 0 内混跑付费评测（正式 Eval v3 归属 Stage 3）。
3. **`REQ-ECO-011`（真实 Nacos + JVM 联调方案）**：在 `examples/interop-nacos-java/` 新增 `docker-compose.yml`（或 `podman-compose` / `scripts/interop_nacos_java.sh`）编排 `nacos/nacos-server:v2.4.3` + 最小 Spring Cloud Alibaba Consumer JVM 容器；验证双向注册发现（含多端点 `Metadata["grpc.port"]`）、W3C `trace_id` 跨 Go↔Java 透传、动态配置非法值拒收回滚与摘流优先 `drain`。若宿主机仍无镜像/JDK，在 GA 放行前明确保持 `BLOCKED` 状态并在具备环境的 staging runner 执行归档。

---

## 4. 受影响文件清单与向后兼容/迁移策略

| 文件路径 | 变更类型 | 旧 → 新迁移 / 兼容说明 |
|---|---|---|
| `core/contract/auth.go` | 修改 | 保留 `AuthVerifier`、`ValidateAuthScheme`、`RegisterAuthScheme`；新增 `Credentials`、`Authenticator`、`HTTPAuthAdapter`、`AuthenticatorToHTTP` |
| `core/contract/context.go` | 新增 | 下沉 `RequestID`/`TraceID`/`Tenant` 的 `ContextWith*` 与 `*FromContext` |
| `core/spi/spi.go` | 修改 | 扩展 `Message` CloudEvents 字段（全部零值兼容）；新增 `Delivery`、`SubscribeOption`、`DeliverySubscriber` |
| `core/spi/invoke.go` | 新增 | 新增 `CallMeta`、`Invoker`、`Middleware`、`Chain` |
| `core/spi/lock.go` | 新增 | 新增 `Lease`、`Locker` |
| `core/host/transport.go` | 修改 | `EndpointAddr` 新增 `Metadata map[string]string`；补全 `RoleWorker.Drain` 自主退出契约注释 |
| `core/host/host.go` | 修改 | Phase 3 收集 `EndpointAddr.Metadata` 合并入 `inst.Metadata`；Phase 5/6 顺序不变 |
| `core/host/func.go`、`worker.go`、`suite.go` | 新增 | `NewFuncComponent`、`NewWorkerTransport`、`Suite`、`WithSuite` |
| `core/httpx/trace.go` | 修改 | `RequestIDFromContext`/`TraceIDFromContext` 改为转发 `core/contract` 并标注 Deprecated |
| `core/httpx/middleware.go` | 修改 | `basePipeline` 在 `preAuthMws` 内侧新增 `syncTraceMw`；`requestIDMw` 写入 `core/contract` 上下文键 |
| `core/httpx/router.go` | 修改 | 新增 server 超时/TLS/`Listener`/`H2C` 选项、`(*Server).Mount`/`(*Group).Mount`、`(*Group).UsePostAuth`、`WithTags`/`WithSummary`/`WithEndpointMeta`/`MaxBodyBytes`、`WithInvokerMiddleware` |
| `core/httpx/sse.go` | 新增 | `SSEEvent`、`WriteSSE` |
| `kit/obs/obs.go` | 修改 | 移除 `core/httpx` import，改用 `core/contract` |
| `kit/obs/admin.go` | 修改 | 新增 `WithReadinessGate(func() bool)` |
| `kit/jobs/jobs.go` | 修改 | 移除 `core/httpx` import，改用 `core/contract`；新增 `WithInvokerMiddleware` |
| `kit/auth/apikey.go` | 修改 | 实现 `contract.Authenticator`；`RequireRole`/`RequirePerm` 改输出标准 JSON 错误体（并提供 `*Codec` 变体） |
| `kit/resilience/ratelimit.go` | 修改 | `write429`/`RateLimit`/`MaxInFlight` 统一使用 JSON `errorWire` / `spi.ErrorCodec` |
| `contrib/auth/oidc/oidc.go` | 修改 | 实现 `contract.Authenticator` |
| `contrib/transport/grpc/grpc.go` | 修改 | 新增 `AuthenticatorAdapter`、`UnaryInvokerMiddleware`；`HTTPVerifierAdapter` 标注 Deprecated |
| `contrib/registry/nacos/nacos.go` | 修改 | 多端点解析、冲突拦截、失败回滚反注册、`Metadata` 透传、可选 `WithRegisterPerProtocolService` |
| `contrib/broker/nats/nats.go` | 修改 | 新增 JetStream Durable Consumer、`spi.DeliverySubscriber`、`Conn()`/`JetStream()` 逃生舱 |
| `contrib/resilience/redis/redis.go` | 修改 | 新增 `Client() redis.UniversalClient` 逃生舱 |
| `contrib/obs/otel/otel.go` | 核查 | 仅依赖 `httpx.RoutePattern`；配合 Bug 1 新增端到端测试（无 API 破坏） |
| `testkit/spitest/*.go` | 新增 | 6 套共享契约 TCK 测试套 |
| `contrib/*/go.mod`、`kit/go.mod`、`testkit/go.mod`、`cmd/ggo/go.mod`、`examples*/go.mod` | 修改 | 版本对齐 `v1.0.0`，移除 `contrib/*`/`kit`/`testkit` 本地 `replace`，清理 `examples*` 的 `v0.0.0` 钉死 |
| `scripts/ci_local.sh`、`scripts/release_version.sh` | 修改/新增 | 逐模块 `GOWORK=off` 门禁、`genproto` 隔离断言、发版版本同步脚本 |
| `examples/cmd/order-svc/main.go`、`examples/cmd/monolith/main.go`、`examples/internal/modules/order/outbox_relay.go` | 修改 | 接线 `HealthRunner` + `WithReadinessGate(h.Ready)`；修复 `OutboxRelay` 停机死锁 |
| `evals/summarize.py` | 修改 | 补齐 `violations_per_task` 并行报告指标 |

> **向后兼容原则**：所有 `v0.6.0-rc` 导出签名均保留（Deprecated 标记但不删除），业务代码可零修改升级至 `v1.0.0`；`docs/sdd/v2/README.md` 需在后续同步修订 `host.EndpointAddr.Metadata` 与 `httpx.MaxBodyBytes` 两条命名。

---

## 5. 失效模式与 Review Focus

| # | 失效模式 / 风险 | 触发场景与后果 | 防御措施 | 锚定测试名 |
|---|---|---|---|---|
| 1 | **`RoleWorker.Drain` 死锁** | Worker 仅在 `Serve(ctx)` 监听 `compCtx.Done()`，`Host` Phase 5 调用 `Drain` 永久阻塞至 30s 超时并返回 `context deadline exceeded` | `NewWorkerTransport` 独立 `stopCh`；`OutboxRelay` 修复；`spitest.TestComponentLifecycle` 强制在不取消 `compCtx` 下调用 `Drain` | `TestHostWorkerDrainDoesNotWaitForShutdownTimeout` |
| 2 | **根 Span `trace_id` 为空** | 无入站 `Traceparent` 时 `requestIDMw` 早于 `otel.Middleware()` 运行，访问日志与错误 JSON 的 `trace_id` 全空 | `preAuthMws` 内侧插 `syncTraceMw` 刷新共享 `st.traceID` 并写 `contract.ContextWithTraceID`；`recoverMw` 回退 `resolveTraceID` | `TestTraceIDPopulatedOnRootSpanLogAndError` |
| 3 | **`WriteTimeout=0` Slowloris 与 SSE goroutine 泄漏** | 为 SSE 设 `WithWriteTimeout(0)` 后慢客户端或断连客户端长期占住连接与发送 goroutine | `WriteTimeout=0` 必须显式传入（默认保持 `s.timeout+5s`）；`ReadHeaderTimeout=5s` 独立生效；`WriteSSE` 响应 `ctx.Done()` 与 `Flush()` 错误立即退出；`SSEEvent.ID/Event` 拒收 `\r`/`\n` | `TestWriteSSECancelAndCRLFRejection`、`TestWriteTimeoutZeroIsExplicitOnly` |
| 4 | **`(*Server).Mount` 鉴权或体上限绕过** | 子路由（如 ConnectRPC/Gin）未声明 `AuthPolicy` 却默认放行，或 `POST`/`PUT` 绕过 `authGate` 与 `MaxBodyBytes` | `Build()` 强制校验 `PolicyUnset` 报错；`Mount` 无 Method 前缀经完整 `authGate` + `postAuthMws` + `MaxBodyBytes` 链；`PolicyPublic` 显式调用 `contract.ClearPrincipal` | `TestHTTPXMountAuthPolicyAndBodyLimitEnforcement` |
| 5 | **Nacos 多端点注册冲突与半注册泄漏** | HTTP 与 gRPC 误配同端口覆盖注册，或第二端点注册失败时第一端点遗留为僵尸实例，或 Java HTTP 负载均衡盲选 gRPC 端口 | `parseAllEndpoints` 校验 `(ip, port)` 冲突 Fail-Closed；失败时逆序回滚反注册；默认单主实例 + `Metadata["ggo.endpoints"]`/`grpc.port`，按协议拆服务需显式 opt-in | `TestNacosRegistryMultiEndpointRegisterAndDeregister`、`TestNacosRegistryRollbackOnPartialFailure` |
| 6 | **`GOWORK=off` 版本漂移与 `genproto` 污染** | 本地开发靠 `go.work` 全绿，外部消费者 `go get` 时因遗留 `replace`/`v0.0.0` 或 `genproto@2019` 冲突无法编译 | `scripts/ci_local.sh` 新增逐模块 `GOWORK=off` 检查与非 Nacos 模块 `genproto@2019`/`tjfoc/gmsm` 禁入断言 | `scripts/ci_local.sh`（`GOWORK=off` 段） |
| 7 | **NATS JetStream 毒丸消息无限重投** | handler 反复 panic 或返回永久错误时未区分 `Nak()` 与 `Term()`，导致队列阻塞 | `panic` 必 `recover` 并在配置 `dlqTopic` 时发 DLQ 后 `Term()`；无 DLQ 时仅允许有限次重投并暴露 `MaxDeliver` | `TestNATSJetStreamPoisonMessageTerminatedToDLQ` |
| 8 | **跨传输凭证伪造 / typed-nil 鉴权器放行** | `WithAuthenticator((*MyAuth)(nil))` 通过 `!= nil` 检查后在运行时 panic 或被误判跳过 | 全部构造器与适配桥统一使用 `contract.IsNil` 校验；`AuthenticatorToHTTP` 键统一小写且克隆切片 | `TestAuthenticatorRejectsTypedNilAndPreservesMetadata` |

---

## 6. 任务拆解与验证计划（DoD）

| 任务 ID | 对应需求 | 工作内容 | 关键测试 / 命令 | 通过标准 |
|---|---|---|---|---|
| `S0-T1` | 修订案 A-1 | 确认并回写 `docs/sdd/constitution.md` LOC 天花板（`core≤3,400`, `kit≤3,300`, `testkit≤950`）与 `docs/sdd/v2/README.md` 符号修正（`host.EndpointAddr.Metadata`、`httpx.MaxBodyBytes`） | 文档评审 Diff | 负责人书面裁决落盘 |
| `S0-T2` | `REQ-V2-S0-001` | 新增 `Credentials`/`Authenticator`/`HTTPAuthAdapter`/`AuthenticatorToHTTP`；迁移 `kit/auth`、`contrib/auth/oidc`、`contrib/transport/grpc` | `go test -race ./core/contract/... ./kit/auth/... ./contrib/auth/oidc/... ./contrib/transport/grpc/...` | 含 `TestAuthenticatorGRPCNoHTTPRequest`、`TestAuthenticatorRejectsTypedNilAndPreservesMetadata` 全绿；`grpc.go` 零 `&http.Request` 构造 |
| `S0-T3` | `REQ-V2-S0-002` | `RequestID`/`TraceID`/`Tenant` 下沉 `core/contract`；清理 `kit/obs` 与 `kit/jobs` 的 `core/httpx` import | `go list -deps ./kit/obs/... ./kit/jobs/... \| grep core/httpx` | 输出为空；全测 `-race` 通过 |
| `S0-T4` | `REQ-V2-S0-003` | 新增 `core/spi/invoke.go`（`CallMeta`/`Invoker`/`Middleware`/`Chain`）及 HTTP/gRPC/NATS/Jobs 薄桥接 | `TestSPIMiddlewareCrossTransportParity` | 4 种传输产生一致 `CallMeta` 执行序与错误处理 |
| `S0-T5` | `REQ-V2-S0-004` | 扩展 `spi.Message`（CloudEvents v1.0）、`Delivery`/`SubscribeOption`/`DeliverySubscriber`、`Locker`/`Lease`、`host.EndpointAddr.Metadata` | `TestSPICloudEventsAndLeaseContracts` | `-race` 全绿；既有 `spi.Message` 调用方零修改编译 |
| `S0-T6` | `REQ-V2-S0-005` | 修复 `core/httpx/middleware.go` `syncTraceMw` 顺序并核查 `contrib/obs/otel` 端到端 span→日志→错误响应 | `TestTraceIDPopulatedOnRootSpanLogAndError` | 无入站 `Traceparent` 时根 Span、`accessLog` 与错误 JSON 三者 `trace_id` 严格相等且非空 |
| `S0-T7` | `REQ-V2-S0-006`、`REQ-V2-S0-007` | `kit/obs.WithReadinessGate` + `examples/cmd/{order-svc,monolith}` 接线；`core/host` 补齐 `NewFuncComponent`/`NewWorkerTransport`/`Suite`/`WithSuite`；修复 `OutboxRelay` | `TestAdminReadyzFollowsHostReadyGate`、`TestHostWorkerDrainDoesNotWaitForShutdownTimeout` | `/readyz` 在 `Ready=false` 时立即返回 503；`OutboxRelay` 在 `compCtx` 未取消下 `<200ms` 完成 `Drain` |
| `S0-T8` | `REQ-V2-S0-008` | `core/host` 透传 `EndpointAddr.Metadata`；`contrib/registry/nacos` 多端点解析、冲突拦截、失败回滚反注册、可选按协议拆服务 | `TestNacosRegistryMultiEndpointRegisterAndDeregister`、`TestNacosRegistryRollbackOnPartialFailure` | 冲突端口报错；部分失败回滚干净；`Deregister` 全端点调用 |
| `S0-T9` | `REQ-V2-S0-010`、`REQ-V2-S0-011` | `core/httpx` 超时/TLS/`Listener`/`H2C`/`Mount`/`UsePostAuth`/Meta/`MaxBodyBytes`/`SSEEvent`/`WriteSSE`；`kit/auth` & `kit/resilience` 统一 `ErrorCodec` | `TestHTTPXMountAuthPolicyAndBodyLimitEnforcement`、`TestWriteSSECancelAndCRLFRejection`、`TestAuthAndResilienceErrorCodecJSON` | `core/` 零外部依赖（`h2c` 走 stdlib `http.Protocols`）；`kit/auth` 与 `kit/resilience` 零明文 `http.Error` |
| `S0-T10` | `REQ-V2-S0-012` | 新建 `testkit/spitest` 6 套 TCK，并在全部 11 个 `contrib/*` 的测试中接入对应契约测试 | `go test -race ./testkit/... ./contrib/...` | 6 套 TCK 全绿，11/11 `contrib/*` 至少接入其适用 TCK |
| `S0-T11` | `REQ-V2-S0-013` | `contrib/broker/nats` JetStream Durable Consumer + `Conn()`/`JetStream()`；`contrib/resilience/redis` `Client()` | `TestNATSJetStreamDurableAckNack`、`TestNATSJetStreamPoisonMessageTerminatedToDLQ`（及 `GGO_INTEGRATION=1` podman NATS/Redis） | 真实 podman 容器验证 `Ack`/`Nack`、重启续消费与逃生舱非空 |
| `S0-T12` | `REQ-V2-S0-009`、`REQ-V2-S0-014`、`REQ-V2-S0-015` | `go.mod` 清理 + `scripts/ci_local.sh` `GOWORK=off` 门禁；`evals/summarize.py` `violations_per_task`；隔离 Linux 性能报告与 Nacos+JVM compose 编排；全仓硬门禁 | `bash scripts/ci_local.sh` | 19+ 模块 `gofmt`/`build`/`vet`/`golangci-lint`/`test -race`/`audit`（`GGO001`–`GGO009` = 0）/依赖边界/`GOWORK=off`/`govulncheck` 全部 `LOCAL-CI PASS` |

---

## 7. 明确不做清单（Explicit Non-Goals）

1. **不在 Stage 0 新增新中间件适配器模块**：`connect`、`watermill`、`kafka`、`koanf`、`k8s`、`etcd`、`sentinel` 全部归属 Stage 1。
2. **不在 Stage 0 实现 `kit/outbox`、`IdempotencyMiddleware` 或 Redis `spi.Locker` 实现**：Stage 0 仅在 `core/spi` 冻结 `Locker`/`Lease` 与 CloudEvents `Message`/`Delivery` 契约，完整分布式一致性引擎归属 Stage 2。
3. **不在 Stage 0 实现 `GGO010`–`GGO014` 或 `go.work` 工作区 CLI**：归属 Stage 2。
4. **不在 Stage 0 实现 `ggo dev`（Podman + Aspire）、`TraceBuffer`、`contrib/mcp` 或 `WithExposeMCPTool` 运行时导出**：归属 Stage 3。
5. **不引入 `golang.org/x/net/http2/h2c` 到 `core/httpx`**：强制使用 Go `1.26+` 标准库 `http.Protocols`。
6. **不删除 `v0.6.0-rc` 已有公共 API**：`AuthVerifier`、`httpx.RequestIDFromContext`/`TraceIDFromContext`、`grpctransport.HTTPVerifierAdapter` 仅标 Deprecated 并保留完整转发语义至 `v2.0`。
7. **不在 Stage 0 重跑付费 LLM Eval v3**：本阶段仅补齐 `evals/summarize.py` 的 `violations_per_task` 并行指标与单测。
8. **不自研协议栈、反射 DI 容器、ORM 或分布式事务代理**（遵循宪法 `P9` 与路线图明确不做边界）。
