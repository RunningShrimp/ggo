# SDD v2 Stage 3：AI 原生闭环、本地分布式运行时与 Agentic 微服务

- 状态：已验收（`v1.6.0` 收口；Stage 0–3 全部工程与门禁通过，`DeepSeek-Flash` Eval v3 210 样本 Token −20.3% 且 0 违规，`pass_at_1` 1.0 vs 1.0 天花板饱和说明见 `evals/PROTOCOL.md`）
- 目标版本：`v2.0`
- 需求范围：`REQ-V2-S3-001` – `REQ-V2-S3-012`
- 上游依据：[roadmap-v1-to-v2.md](../../roadmap-v1-to-v2.md)、[SDD v2 索引与权威符号注册表](README.md)、[constitution.md](../constitution.md)
- 前置阶段依赖：
  - Stage 0：`core/contract` 传输无关 `Authenticator` 与上下文键（`RequestIDFromContext`/`TraceIDFromContext`/`TenantFromContext`）、`core/spi`（`CallMeta`/`Invoker`/`Middleware`）、`core/host` `(*Host).Ready()`、`core/httpx`（`Mount`/`SSEEvent`/`WriteSSE`/`WithEndpointMeta`）；
  - Stage 2：`ggo check --workspace`、`ggo map --workspace`、`GGO010`–`GGO014`（含 `GGO014` 高基数属性规则）、`kit/jobs` 及 Temporal/Restate 集成边界。

---

## 1. 目标版本、需求清单（`REQ-V2-S3-001`–`012`）与宪法/LOC 预算影响

### 1.1 目标版本定位

在不破坏标准 `go build`、不引入黑盒编译器或运行时反射 DI 的前提下，为 gGo `v2.0` 交付三项差异化能力：
1. **开放式本地分布式开发闭环**：`ggo dev`（rootless Podman + 独立 Aspire OTLP 面板 `:18888`）+ 闭环运行时 MCP 工具（`ggo_smoke_call` / `ggo_trace_inspect`），打通 `改代码 → 静态检查 → 真实调用 → 查实时 Trace` 全链路。
2. **单一事实契约（SSOT）Agentic 微服务**：由 `core/httpx.EndpointMeta` 启动期单遍编译出 HTTP、ConnectRPC、OpenAPI 3.1.0、运行时 MCP Tool（`contrib/mcp`）、可选 A2A Agent Card 与 OTel Weaver Telemetry Schema，且运行时 MCP 调用 100% 复用 `spi.Invoker` 鉴权与治理管线。
3. **可审计量化评测 v3**：在 `evals/tasks_v3.json` 中纳入多服务排障、分布式 bug 复现与闭环 Trace 任务，修复 `REQ-SEC-014` 违规密度打平口径并消除共享 `/tmp/ggo-mcp-gocache` 安全隐患。

### 1.2 需求清单（`REQ-V2-S3-001`–`012`）

| 需求编号 | 归属模块 | 需求描述 | 核心验收标准 |
|---|---|---|---|
| `REQ-V2-S3-001` | `cmd/ggo` | `ggo dev` rootless Podman 声明式本地编排（`ggo.dev.yaml`） | 支持 `postgres`/`redis`/`nats`/`nacos` 依赖容器复用标签、健康检查等待与缺失 `podman` 返回退出码 `3`；零 `core/` 运行时依赖。 |
| `REQ-V2-S3-002` | `cmd/ggo` | `ggo dev` 集成独立 Aspire OTLP 面板（`mcr.microsoft.com/dotnet/aspire-dashboard`） | 默认仅绑定 `127.0.0.1` 的 `:18888`（UI）、`:4317`（OTLP gRPC）、`:4318`（OTLP HTTP），自动向原生 Go 子服务注入 `OTEL_EXPORTER_OTLP_ENDPOINT` 等环境变量。 |
| `REQ-V2-S3-003` | `cmd/ggo` | 原生 Go 进程托管、优雅 `SIGTERM` 启停与双栈端口冲突检测 | 进程组隔离启停（超时升级 `SIGKILL`），启动前同时探测 IPv4/IPv6 绑定冲突，消除 RuoYi 陈旧 IPv4 `:8080` 监听器静默屏蔽缺陷。 |
| `REQ-V2-S3-004` | `kit/obs`、`contrib/obs/otel` | `kit/obs.TraceBuffer` 有界脱敏环形缓冲区与 `/debug/traces` 双锁门控 | 默认关闭；**同时**满足 `GGO_DEV_TRACE_INSPECT=1` 与 loopback 绑定（且非 `allowPublicBind`）才注册路由；复用 `kit/obs` 既有脱敏逻辑；`kit/obs` 零 OTel 依赖。 |
| `REQ-V2-S3-005` | `cmd/ggo/mcp` | `ggo_trace_inspect` MCP 工具 | 支持按 `trace_id`/`route`/`status_gte`/`min_latency_ms`/`limit` 过滤；仅允许访问 loopback `admin_url`；复用 `trimSlice` 保证 `MaxChars` 内输出合法 JSON。 |
| `REQ-V2-S3-006` | `cmd/ggo/mcp` | `ggo_smoke_call` SSRF 加固闭环调用工具 | 仅允许 `127.0.0.1`/`[::1]`/`localhost`、禁重定向、禁环境变量代理、强超时与体上限；对照 OpenAPI/`EndpointMeta` 校验响应并在单次往返内返回关联 `TraceBuffer` Span。 |
| `REQ-V2-S3-007` | `cmd/ggo/mcp` | 修复 `cmd/ggo/mcp/tools.go` 共享 `GOCACHE` 缺陷 | 将 `/tmp/ggo-mcp-gocache` 替换为每用户隔离缓存目录（`0o700` 校验且拒绝他人拥有或符号链接目录），消除并发与多用户投毒风险。 |
| `REQ-V2-S3-008` | `core/httpx`、`contrib/mcp` | `httpx.WithExposeMCPTool` 声明与 `contrib/mcp` 运行时 MCP Server | `core/httpx` 仅存纯标准库元数据；`contrib/mcp` 启动期单遍编译 JSON Schema，每笔调用经由统一 `spi.Invoker` 管线，100% 继承 `Authenticator`/`RequirePerm`/校验/限流/审计/OTel。 |
| `REQ-V2-S3-009` | `contrib/mcp` | 可选 A2A Agent Card（`/.well-known/agent.json`）与异步任务桥接 | 从同一 `EndpointMeta` 生成标准 Agent Card；长周期持久化 Agent 循环通过窄接口委托 Temporal/Restate 或 `kit/jobs`，不自研工作流引擎。 |
| `REQ-V2-S3-010` | `cmd/ggo` | `ggo docs --otel-weaver` Telemetry Schema 导出与 CI 校验 | 导出低基数 Weaver registry YAML（联动 `GGO014`），可选调用 `weaver registry check`（缺失返回退出码 `3`）。 |
| `REQ-V2-S3-011` | `contrib/ai` | 可选供应商中立 LLM 客户端观测与 SSE 取消级联 | 输出 OTel GenAI 语义指标（模型、输入/输出 Token、TTFT、429 重试、成本估算 hook），默认不记录原始 Prompt/Completion；与 `httpx.WriteSSE` 的 `ctx.Cancel` 级联联动。 |
| `REQ-V2-S3-012` | `evals/` | 量化 AI Eval v3（`evals/tasks_v3.json`）与双门禁统计修正 | 覆盖多服务排障、分布式 bug 复现、闭环 Trace 与 MCP 鉴权对等任务；以 `violations_per_task` 主门禁 + `violation_density`（带 CI/平局容差）双口径解决 `REQ-SEC-014` 打平争议。 |

### 1.3 宪法合规与 LOC 预算影响（修订案 A-3）

Stage 3 严格遵循 [constitution.md](../constitution.md) 的 `P1`–`P9`：
- **`core/` 零运行时膨胀**：`podman`、MCP Go SDK、OTel SDK 与 LLM SDK **绝不**进入 `core/` 或 `kit/`；`core/httpx` 仅增加纯标准库元数据字段、`WithExposeMCPTool` 选项及 `EndpointInvoker` 导出访问器。
- **`kit/` 零跨 `kit` 依赖**：`kit/obs.TraceBuffer` 仅使用 Go 标准库与 `core/contract`（Stage 0 下沉上下文键后，消除 `kit/obs/obs.go` 对 `core/httpx` 的旧依赖）。
- **独立生态模块隔离**：`contrib/mcp` 与 `contrib/ai` 拥有独立 `go.mod` 并加入 `go.work`，通过 `GOWORK=off` 门禁验证；不选用运行时 MCP/AI 能力的服务二进制体积零增加。

| 模块 / 层级 | `v0.6-rc` 实测 | 修订案 A-3 上限 | Stage 3 预计增量 | 预算合规说明 |
|---|---:|---:|---:|---|
| `core/` | 2,774 | 3,500 | +40 至 +70 | 仅 `core/httpx` 的 `MCPToolMeta`、`WithExposeMCPTool` 与 `EndpointInvoker` 接线 |
| `kit/` | 2,298 | 4,100 | +180 至 +260 | `kit/obs/tracebuffer.go`、提取共用脱敏逻辑、`admin.go` `/debug/traces` 双锁门控 |
| `analyzer/` | 1,097 | 1,600 | 0 | 复用 Stage 2 的 `GGO010`–`GGO014`，本阶段不新增规则 |
| `cmd/ggo/` | 1,450 | 3,700 | +550 至 +750 | `internal/dev`（`ggo dev`）、`internal/weaver`、`mcp/runtime_tools.go`、每用户 `GOCACHE` |
| `testkit/` | 350 | 950 | 0 | 复用 Stage 0–2 测试底座 |
| `contrib/mcp` | （新模块） | 独立 `go.mod` | ~400–600 | 隔离 `github.com/modelcontextprotocol/go-sdk` 运行时依赖 |
| `contrib/ai` | （新模块） | 独立 `go.mod` | ~300–450 | 隔离 OTel GenAI 语义指标与可选 LLM 包装 |
| `contrib/obs/otel` | 现有模块 | 独立 `go.mod` | +60 至 +90 | 新增薄 `SpanProcessor` 适配器写入 `obs.TraceBuffer` |

> 以 [constitution.md §3](../constitution.md) 已批准的 A-3 为准。五模块合计不超过 13,850 非测试 Go LOC，单项独立校验。上表以 v0.6-rc 为历史参照，预计增量不作为验收依据。

---

## 2. 架构与关键流程 Mermaid 图

### 2.1 `ggo dev` Podman + Aspire OTLP Dashboard 拓扑

```mermaid
flowchart TB
    DEV["开发者 / AI Agent"] --> CLI["ggo dev (cmd/ggo)"]
    CLI -->|"port check (tcp4/tcp6)"| PORTS["端口冲突预检 (:8080, :9091, :18888)"]
    CLI -->|"rootless podman + reuse labels"| PODNET

    subgraph PODNET["Podman 网络 (rootless): ggo-dev-project"]
        PG["postgres (可选)"]
        RD["redis (可选)"]
        NT["nats (可选)"]
        NC["nacos (可选)"]
        ASP["aspire-dashboard | UI 127.0.0.1:18888 | OTLP :4317/:4318"]
    end

    CLI -->|"fork + env inject + SIGTERM group"| SVC1["原生 Go 服务: order-svc | Admin 127.0.0.1:9091/debug/traces"]
    CLI -->|"fork + env inject + SIGTERM group"| SVC2["原生 Go 服务: inventory-svc | Admin 127.0.0.1:9092/debug/traces"]

    SVC1 -->|"OTLP gRPC/HTTP"| ASP
    SVC2 -->|"OTLP gRPC/HTTP"| ASP
    SVC1 --> PG
    SVC1 --> NT
    SVC2 --> PG
    SVC2 --> RD
    SVC1 -. "Nacos 发现 (可选)" .-> NC
    DEV -. "浏览器查看 Trace/Logs/Metrics" .-> ASP
```

### 2.2 闭环运行时 MCP 时序（`Code -> ggo check -> ggo_smoke_call -> ggo_trace_inspect`）

```mermaid
sequenceDiagram
    participant AI as AI Coding Agent
    participant MCP as cmd/ggo mcp (stdio)
    participant AZ as analyzer (GGO001-014)
    participant SVC as order-svc (127.0.0.1)
    participant ADM as AdminServer (/debug/traces)
    participant BUF as kit/obs.TraceBuffer

    AI->>MCP: ggo_check (mode=diff)
    MCP->>AZ: Run(root, diff)
    AZ-->>MCP: Report (passed=true)
    MCP-->>AI: JSON 报告

    AI->>MCP: ggo_smoke_call (POST http://127.0.0.1:8080/v1/orders)
    MCP->>MCP: Loopback SSRF 校验 + 禁重定向 + 禁代理
    MCP->>SVC: HTTP/Connect 请求 + traceparent (00-traceID-spanID-01)
    SVC->>BUF: SpanProcessor 写入脱敏 Span (order-svc / 下游)
    SVC-->>MCP: 201 Created + JSON 响应体
    MCP->>MCP: 对照 EndpointMeta / OpenAPI 校验状态与结构
    MCP->>ADM: GET http://127.0.0.1:9091/debug/traces?trace_id=...
    ADM->>BUF: Query(filter)
    BUF-->>ADM: 脱敏 Span 快照列表
    ADM-->>MCP: JSON Spans
    MCP-->>AI: 单次往返汇总 (response + schema_check + spans, trimSlice)

    opt 需要继续下钻过滤
        AI->>MCP: ggo_trace_inspect (route, status_gte, min_latency_ms)
        MCP->>ADM: GET http://127.0.0.1:9091/debug/traces?...
        ADM-->>MCP: 过滤后的脱敏 Span 列表
        MCP-->>AI: 合法截断 JSON
    end
```

### 2.3 SSOT `EndpointMeta` 多端扇出架构

```mermaid
flowchart LR
    META["core/httpx.EndpointMeta (Method, Pattern, Policy, Perm, ReqType, RespType, Fields, MCPTool)"]
    INV["spi.Invoker 统一管线 (Authenticator, RequirePerm, Validate, RateLimit, Audit, OTel)"]

    META --> HTTP["REST HTTP (core/httpx)"]
    META --> CONN["ConnectRPC / gRPC (contrib/transport/connect)"]
    META --> OAS["OpenAPI 3.1.0 (contrib/openapi)"]
    META --> RMCP["运行时 MCP Tools (contrib/mcp)"]
    META --> A2A["A2A Agent Card (/.well-known/agent.json)"]
    META --> WVR["OTel Weaver Schema (ggo docs --otel-weaver)"]

    HTTP --> INV
    CONN --> INV
    RMCP --> INV
    A2A --> JOBS["异步任务桥 (kit/jobs 或 Temporal/Restate)"]
    WVR --> CI["CI: weaver registry check + GGO014"]
```

---

## 3. 详细设计与精确 Go 契约

### 3.1 `ggo dev` 本地分布式编排器（`cmd/ggo/internal/dev`）

#### 3.1.1 关键约束与安全默认（`P7`/`P8`）

1. **仅使用 rootless Podman**：不探测或假设 Docker daemon；执行前以 `exec.LookPath("podman")` 检测，缺失时退出码为 `3`（与现有 `cmd/ggo/main.go` `cmdSDK` 约定一致）。所有外部命令使用 `exec.CommandContext` + 参数切片 + `--` 隔离，禁止经 shell 拼接命令字符串。
2. **容器复用标签**：每个依赖容器与 Aspire 面板打标：
   - `io.ggo.dev.project=<project>`
   - `io.ggo.dev.service=<dep_name>`
   - `io.ggo.dev.spec_hash=<sha256前16位(image+ports+env+mounts)>`
   若同名容器运行中且 `spec_hash` 一致则直接复用（秒级重启）；哈希变更则先 stop/rm 再重建；仅对明确声明的项目标签容器操作，绝不误删用户其他容器。
3. **独立 Aspire OTLP 面板**：默认启用 `mcr.microsoft.com/dotnet/aspire-dashboard`（版本可通过 `ggo.dev.yaml` 钉死或使用框架默认锁版本标签，禁止隐式拉取无版本 `latest` 生产镜），端口映射**强制绑定 `127.0.0.1`**：
   - `127.0.0.1:18888 -> 18888`（Web UI，可配置 `dashboard.ui_port`）
   - `127.0.0.1:4317 -> 18889` / `127.0.0.1:4318 -> 18890`（OTLP gRPC / HTTP，依据镜像端口约定通过配置显式声明）
   - 开发期仅在 loopback 绑定前提下设置 `DOTNET_DASHBOARD_UNSECURED_ALLOW_ANONYMOUS=true`；若配置尝试将面板绑至非 loopback 地址，`Validate()` 立即拒绝启动（Fail-Closed `P8`）。
4. **双栈端口冲突预检（修复 RuoYi 陈旧 IPv4 `:8080` 陷阱）**：`CheckPorts` 在拉起容器或编译服务前，对每个声明端口**同时**尝试 `net.Listen("tcp4", "127.0.0.1:<p>")` 与 `net.Listen("tcp6", "[::1]:<p>")`（并在必要时探测 `0.0.0.0:<p>`），任意一栈被占用立即 fail-fast 并返回明确冲突端口与排查建议（如 `lsof -iTCP:<p> -sTCP:LISTEN`），避免旧 IPv4 进程存留时新进程静默仅绑 IPv6。
5. **进程组优雅重启（`P7`）**：每个原生 Go 服务以 `Setpgid: true` 启动，复用 `cmd/ggo/mcp/tools.go` 的进程组清理模式：退出或重启时先向 `-pid` 发送 `SIGTERM` 并等待 `shutdown_timeout`（默认 `10s`），超时升级 `SIGKILL` 并回收全部子进程；日志行按行带服务名前缀多路复用且限长（防止单行日志刷爆内存）。
6. **自动注入环境变量**：
   - `OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:<otlp_http_port>`（及 gRPC 选项说明）
   - `OTEL_SERVICE_NAME=<service.name>`
   - `GGO_DEV_TRACE_INSPECT=1`
   - `GGO_DEV_ADMIN_ADDR=127.0.0.1:<admin_port>` 与 `GGO_DEV_HTTP_ADDR=127.0.0.1:<http_port>`
   - 依赖 DSN 与地址：`DATABASE_URL` / `REDIS_ADDR` / `NATS_URL` / `NACOS_ADDR`（与 `deps` 映射；密码仅从 `.env` 或临时随机值生成，不硬编码生产凭证且在日志输出中脱敏）。

#### 3.1.2 `ggo.dev.yaml` 声明式 Schema

```yaml
version: 1
project: ecommerce-local

dashboard:
  enabled: true
  image: mcr.microsoft.com/dotnet/aspire-dashboard:9.5
  ui_port: 18888
  otlp_grpc_port: 4317
  otlp_http_port: 4318

deps:
  postgres:
    image: docker.io/library/postgres:17-alpine
    port: 5432
    healthcheck: ["pg_isready", "-U", "ggo"]
    env:
      POSTGRES_USER: ggo
      POSTGRES_PASSWORD: "${GGO_DEV_PG_PASSWORD:-devonly}"
      POSTGRES_DB: ggo_dev
  redis:
    image: docker.io/library/redis:7.4-alpine
    port: 6379
    healthcheck: ["redis-cli", "ping"]
  nats:
    image: docker.io/library/nats:2.11-alpine
    args: ["-js"]
    port: 4222
    healthcheck: ["wget", "-qO-", "http://127.0.0.1:8222/healthz"]
  nacos:
    enabled: false
    image: docker.io/nacos/nacos-server:v2.4.3
    port: 8848
    env:
      MODE: standalone
    healthcheck: ["curl", "-sf", "http://127.0.0.1:8848/nacos/v1/console/health/readiness"]

services:
  - name: order-svc
    dir: ./examples/cmd/order-svc
    args: ["--demo"]
    http_port: 8080
    admin_port: 9091
    depends_on: [postgres, nats]
    ready_url: http://127.0.0.1:9091/readyz
    env:
      LOG_LEVEL: debug
    watch: ["./examples/order", "./examples/cmd/order-svc"]
```

#### 3.1.3 Go 契约（`cmd/ggo/internal/dev`）

```go
package dev

type Config struct {
	Version   int           `yaml:"version"`
	Project   string        `yaml:"project"`
	Dashboard DashboardSpec `yaml:"dashboard"`
	Deps      map[string]DepSpec `yaml:"deps"`
	Services  []ServiceSpec `yaml:"services"`
}

type DashboardSpec struct {
	Enabled      bool   `yaml:"enabled"`
	Image        string `yaml:"image"`
	BindHost     string `yaml:"bind_host"` // 仅允许 127.0.0.1 / ::1 / localhost
	UIPort       int    `yaml:"ui_port"`
	OTLPGRPCPort int    `yaml:"otlp_grpc_port"`
	OTLPHTTPPort int    `yaml:"otlp_http_port"`
}

type DepSpec struct {
	Enabled     *bool             `yaml:"enabled,omitempty"`
	Image       string            `yaml:"image"`
	Port        int               `yaml:"port"`
	Args        []string          `yaml:"args,omitempty"`
	Env         map[string]string `yaml:"env,omitempty"`
	Healthcheck []string          `yaml:"healthcheck,omitempty"`
}

type ServiceSpec struct {
	Name       string            `yaml:"name"`
	Dir        string            `yaml:"dir"`
	Args       []string          `yaml:"args,omitempty"`
	HTTPPort   int               `yaml:"http_port"`
	AdminPort  int               `yaml:"admin_port"`
	DependsOn  []string          `yaml:"depends_on,omitempty"`
	ReadyURL   string            `yaml:"ready_url,omitempty"`
	Env        map[string]string `yaml:"env,omitempty"`
	Watch      []string          `yaml:"watch,omitempty"`
}

type Option func(*options) error

func WithConfigPath(path string) Option
func WithPodmanBin(bin string) Option
func WithShutdownTimeout(d time.Duration) Option
func WithOutput(stdout, stderr io.Writer) Option

type PortConflict struct {
    Port int
    Network, Reason string
}
type StatusReport struct {
    Project string `json:"project"`
    Containers map[string]string `json:"containers"`
    Services map[string]int `json:"services"`
}
type Runner struct{ /* unexported */ }

// NewRunner 符合 GGO008：校验配置、project/service 名正则、loopback 绑定约束与 podman 可用性。
func NewRunner(ctx context.Context, opts ...Option) (*Runner, error)

// CheckPorts 同时探测 tcp4 与 tcp6，返回所有冲突项。
func (r *Runner) CheckPorts(ctx context.Context) ([]PortConflict, error)

// Run 执行：CheckPorts -> EnsureDeps(含 Aspire) -> WaitHealthy -> StartServices -> 监听信号/文件变更优雅重启。
func (r *Runner) Run(ctx context.Context) error

// Down 停止受管 Go 进程并可选清理带 io.ggo.dev.project 标签的容器。
func (r *Runner) Down(ctx context.Context, removeContainers bool) error

// Status 返回当前受管依赖容器与服务进程快照（供 ggo dev status --format=json 使用）。
func (r *Runner) Status(ctx context.Context) (StatusReport, error)
```

---

### 3.2 闭环运行时 MCP（`kit/obs.TraceBuffer` 与 `cmd/ggo/mcp`）

#### 3.2.1 `kit/obs.TraceBuffer` 与 `/debug/traces` 双锁门控

1. **有界内存设计（`P7`）**：环形缓冲区同时受四个硬上限约束：
   - `maxSpans`（默认 `4096`，写入超限时淘汰最旧 Span）
   - `maxBytes`（默认 `16 << 20` 即 16 MiB，按序列化估算字节淘汰最旧 Span，防止超大属性 OOM）
   - `ttl`（默认 `5 * time.Minute`，查询与写入期惰性清理过期 Span）
   - `maxAttrsPerSpan`（默认 `32`）与 `maxAttrValueBytes`（默认 `512` 字节）
   - 并发读写经 `sync.RWMutex` 保护，绝不在持有写锁时执行 I/O 或日志调用；内部维护零分配淘汰计数 `droppedCount` 供诊断输出。
2. **复用既有脱敏逻辑（`P9`）**：将 `kit/obs/obs.go` 中的 `isSensitive`、`isSensitiveVal`、`scrubAny` 抽出同包内部复用（不再复制一份规则列表）；所有 `SpanRecord.Attributes` 与 `StatusMsg` 在**入队时**（而非仅查询时）执行脱敏，确保密钥/Token/Bearer 值/`Cookie`/`Authorization` 永不驻留内存。
3. **Fail-Closed 双锁门控（`P8`）**：参照 `kit/obs/admin.go` 既有 `WithPprof`（`GGO_PPROF_ENABLED`）与 loopback/private 校验逻辑，`/debug/traces` **更严格**（仅允许纯 loopback，不允许私网 IP `10.x`/`192.168.x`）：
   - 条件 A：环境变量 `GGO_DEV_TRACE_INSPECT == "1"`（严格相等，拒绝 `"true"` 模糊放宽）；
   - 条件 B：`AdminServer` 绑定主机为 `127.0.0.1`、`::1` 或 `localhost`，且 `WithAllowPublicAdminBind(true)` **未**启用。
   - **冲突行为**：
     - 传入 `WithTraceBuffer(buf)` 但 `GGO_DEV_TRACE_INSPECT != "1"`：不挂载 `/debug/traces`，记录单条 `slog.Warn`（避免生产误传配置即暴露接口）；
     - `GGO_DEV_TRACE_INSPECT == "1"` 且传入 `WithTraceBuffer(buf)`，但绑定地址非 loopback 或 `allowPublicBind == true`：`NewAdminServer` 直接返回 `error` 拒绝启动（Fail-Closed）。
   - 同时限制 `/debug/traces` 查询仅接受 `GET`，强制 `limit <= 200`（默认 `50`），响应设置 `Cache-Control: no-store` 与 `X-Content-Type-Options: nosniff`。

```go
package obs

type SpanRecord struct {
	TraceID      string         `json:"trace_id"`
	SpanID       string         `json:"span_id"`
	ParentSpanID string         `json:"parent_span_id,omitempty"`
	Service      string         `json:"service,omitempty"`
	Name         string         `json:"name"`
	Kind         string         `json:"kind,omitempty"`
	Route        string         `json:"route,omitempty"`
	StatusCode   int            `json:"status_code,omitempty"` // HTTP/RPC 业务状态码
	Error        bool           `json:"error,omitempty"`
	StatusMsg    string         `json:"status_msg,omitempty"`
	StartTime    time.Time      `json:"start_time"`
	DurationMs   float64        `json:"duration_ms"`
	Attributes   map[string]any `json:"attributes,omitempty"`
}

type TraceQuery struct {
	TraceID      string
	Route        string
	StatusGTE    int
	MinLatencyMs float64
	Limit        int // 0 -> 默认 50；上限 200
}

type TraceQueryResult struct {
	Total   int          `json:"total"`
	Dropped uint64       `json:"dropped"`
	Spans   []SpanRecord `json:"spans"`
}

type TraceBufferOption func(*traceBufferCfg) error

func WithTraceBufferMaxSpans(n int) TraceBufferOption
func WithTraceBufferMaxBytes(n int) TraceBufferOption
func WithTraceBufferTTL(d time.Duration) TraceBufferOption
func WithTraceBufferSensitiveKeys(keys ...string) TraceBufferOption

// NewTraceBuffer 符合 GGO008，创建并发安全、自动脱敏的有界 Span 环形缓冲区。
func NewTraceBuffer(opts ...TraceBufferOption) (*TraceBuffer, error)

func (b *TraceBuffer) Record(rec SpanRecord)
func (b *TraceBuffer) Query(q TraceQuery) TraceQueryResult
func (b *TraceBuffer) Handler() http.Handler // GET /debug/traces 查询处理器

// kit/obs/admin.go 新增 AdminOption（配合既有 NewAdminServer）
func WithTraceBuffer(buf *TraceBuffer) AdminOption
```

**`contrib/obs/otel` 极薄接入桥**：复用 `contrib/obs/otel/otel.go` 已有的 `WithSpanProcessor(sp sdktrace.SpanProcessor)`，新增 `NewTraceBufferProcessor(buf *obs.TraceBuffer) sdktrace.SpanProcessor`（依据宪法 §2 `contrib -.可选适配.-> kit`），在 `OnEnd(s sdktrace.ReadOnlySpan)` 内完成字段投影与非阻塞 `buf.Record`。不启用 `TraceBuffer` 时零额外内存与 CPU 开销。

#### 3.2.2 `ggo_trace_inspect` MCP 工具（`cmd/ggo/mcp`）

- 严格复用现有 `cmd/ggo/mcp/tools.go` 的 `trimSlice` 泛型截断函数，确保超出 `MaxChars` 时返回合法截断 JSON 且 `truncated: true`。
- 强校验 `admin_url` 经过统一的 `validateLoopbackURL` 门卫（仅允许 `http` 协议且 host 严格为 `127.0.0.1`、`::1` 或 `localhost`，拒绝 userinfo、非标准协议与外网 IP）。
- 缺省 `admin_url` 从环境变量 `GGO_DEV_ADMIN_ADDR` 或 `http://127.0.0.1:9091` 推导；若目标服务未开启 `/debug/traces`（返回 `404`），返回结构化 `isError: true` 提示如何经 `ggo dev` 开启双锁。

```go
type traceInspectIn struct {
	AdminURL     string  `json:"admin_url,omitempty"`
	TraceID      string  `json:"trace_id,omitempty"`
	Route        string  `json:"route,omitempty"`
	StatusGTE    int     `json:"status_gte,omitempty"`
	MinLatencyMs float64 `json:"min_latency_ms,omitempty"`
	Limit        int     `json:"limit,omitempty"`
}

type traceInspectOut struct {
	Source    string           `json:"source"`
	Total     int              `json:"total"`
	Dropped   uint64           `json:"dropped"`
	Truncated bool             `json:"truncated,omitempty"`
	Spans     []traceSpanEntry `json:"spans"`
}
```

#### 3.2.3 `ggo_smoke_call` SSRF 加固闭环调用工具（`cmd/ggo/mcp`）

**SSRF 防御硬约束（`P8`）**：
1. **严格 Host 白名单**：仅允许 `127.0.0.1`、`[::1]`、`localhost`（不区分大小写，先去尾点再比对；禁止 `0.0.0.0`、`::`、局域网 RFC1918、`169.254.169.254` 云元数据、IPv4-mapped IPv6 如 `::ffff:169.254.169.254`）。
2. **自定义 `DialContext` 防 DNS Rebinding**：禁止任意 DNS 解析——若 host 为 `localhost`，`DialContext` 硬编码仅拨号 `127.0.0.1:<port>` 或 `[::1]:<port>`；若 host 为 IP 字面量，强制校验 `ip.IsLoopback() && ip.Unmap().IsLoopback()`（Go `net/netip.Addr` 解析并 `Unmap()`）。
3. **禁止代理与重定向**：`http.Transport{Proxy: nil}`（防 `HTTP_PROXY`/`ALL_PROXY` 绕过 loopback）；`CheckRedirect` 返回 `http.ErrUseLastResponse`（绝不自动跟随 `301`/`302`/`307`/`308` 到外部或元数据地址）。
4. **严格边界**：仅允许 `GET`/`POST`/`PUT`/`PATCH`/`DELETE`/`HEAD` 方法；协议仅限 `http`/`https`（禁 `file://`/`gopher://`）；请求头黑名单禁止覆写 `Host`、`X-Forwarded-For`；请求超时默认 `10s`（上限 `30s`）；响应体 `io.LimitReader` 限制 `<= 1 MiB`。
5. **契约校验与 Trace 关联**：
   - 每次请求自动生成合法 16B `traceID` 与 8B `spanID`，注入 W3C `traceparent: 00-<traceID>-<spanID>-01`；
   - 若提供 `snapshot`（经 `contract.Load` + `os.Root` 限域），通过 `cmd/ggo/internal/contract` 的 `(*Snapshot).CheckResponse(method, path string, status int, mediaType string, body []byte) error` 复用现有本地 Schema 解析器，核验响应 HTTP 状态码及顶层 JSON 结构字段是否与 OpenAPI 3.1.0 契约一致；
   - 紧接向 `admin_url/debug/traces?trace_id=<traceID>` 拉取关联 Span（支持短暂重试最多 3 次 × 50ms 以等待异步 `BatchSpanProcessor`/缓冲落盘），经 `trimSlice` 控制在 `MaxChars` 内一次性返回。多进程示例可在启动 `ggo mcp` 时显式设置 `GGO_DEV_TRACE_PEERS`，以逗号分隔最多 7 个附加管理端 URL。调用前一并校验 loopback，按同一 trace_id 查询，共享总超时，不转发业务请求头。

```go
type smokeCallIn struct {
	Method      string            `json:"method"`
	URL         string            `json:"url"`
	Headers     map[string]string `json:"headers,omitempty"`
	Body        string            `json:"body,omitempty"`
	AdminURL    string            `json:"admin_url,omitempty"`
	Snapshot    string            `json:"snapshot,omitempty"` // 可选：root 限域 OpenAPI 快照路径
	TimeoutSec  int               `json:"timeout_sec,omitempty"`
	FetchTraces *bool             `json:"fetch_traces,omitempty"` // 默认 true
}

type smokeCallOut struct {
	TraceID        string           `json:"trace_id"`
	Status         int              `json:"status"`
	LatencyMs      float64          `json:"latency_ms"`
	ContentType    string           `json:"content_type,omitempty"`
	BodyPreview    string           `json:"body_preview,omitempty"`
	ContractIssues []string         `json:"contract_issues,omitempty"`
	TraceError     string           `json:"trace_error,omitempty"`
	Truncated      bool             `json:"truncated,omitempty"`
	Spans          []traceSpanEntry `json:"spans,omitempty"`
}
```

#### 3.2.4 每用户隔离 `GOCACHE` 修复（`cmd/ggo/mcp/tools.go`）

当前 `cmd/ggo/mcp/tools.go` 第 194 行使用共享临时目录 `filepath.Join(os.TempDir(), "ggo-mcp-gocache")`，在多用户主机或容器共享 `/tmp` 场景存在权限冲突与符号链接投毒风险。替换为内部函数 `userGoCacheDir() (string, error)`：
1. 优先取 `os.UserCacheDir()` 下的 `ggo-mcp-gocache`；
2. 若 `UserCacheDir` 不可用（如精简无 `HOME` 容器），兜底 `filepath.Join(os.TempDir(), fmt.Sprintf("ggo-mcp-gocache-%d", os.Getuid()))`；
3. 创建目录前通过 `os.Lstat` 确认非符号链接、归属当前 UID（Unix 检查 `stat.Uid == uint32(os.Getuid())`），并以 `0o700` 创建/校验权限；失败时明确报错而非静默回退共享目录。

> 另注：`evals/PROTOCOL.md` 早期章节记录的历史工具名（`ggo_project_map`/`ggo_endpoint_inspect`/`ggo_check_diff`）与实际 `cmd/ggo/mcp/tools.go` 注册的 5 个工具（`ggo_check`/`ggo_map`/`ggo_delta`/`ggo_run_behavior_test`/`ggo_contract_snapshot`）存在命名差异；Stage 3 新增 `ggo_trace_inspect` 与 `ggo_smoke_call` 后，`ggo mcp` 合计导出 **7 个工具**，并同步更新 `evals/PROTOCOL.md`。

---

### 3.3 Agentic 微服务 SSOT（`EndpointMeta` → 运行时 MCP Tools & A2A & OTel Weaver）

#### 3.3.1 `core/httpx` 声明式扩展（零 MCP SDK 依赖）

在 `core/httpx/router.go` 中扩展 `EndpointMeta` 与 `EndpointOption`：

```go
// MCPToolMeta 记录可导出为运行时 MCP Tool 的纯标准库元数据。
type MCPToolMeta struct {
	Name        string
	Description string
}

// EndpointMeta 新增字段（向后兼容：未标记时 MCPTool 为 nil）
type EndpointMeta struct {
	Method        string
	Pattern       string
	Policy        contract.AuthPolicy
	Perm          string
	AuthScheme    string
	SuccessStatus int
	ReqType       reflect.Type
	RespType      reflect.Type
	ErrorSpecs    []contract.ErrorSpec
	Fields        []FieldMeta
	MCPTool       *MCPToolMeta
}

var mcpToolNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)

// WithExposeMCPTool 声明端点可由 contrib/mcp 导出为运行时 MCP Tool。
// name 必须匹配 ^[a-z][a-z0-9_]{0,63}$ 且不可在同一 Server 内重复；空 desc 启动期失败。
func WithExposeMCPTool(name, desc string) EndpointOption

// EndpointInvoker 返回绑定在完整鉴权/校验/中间件管线上的统一 spi.Invoker，
// 供 contrib/mcp 在同一进程内复用，杜绝绕过 authGate 或重复反射。
func (s *Server) EndpointInvoker(method, pattern string) (spi.Invoker, bool)
```

调用约定：仅支持显式标记的强类型端点。查找阶段不冻结路由，以便随后挂载 MCP。首次调用触发完整 `Build()`，失败则拒绝调用。输入为 JSON 请求体 `[]byte`，由适配器将路径与查询参数分别放入 `CallMeta.Metadata[":path."+name]` 与 `CallMeta.Metadata[":query"]`（URL 编码）。其余非冒号前缀的元数据来自传输层请求头。框架忽略传入的 Principal，重新鉴权。成功返回编码后的 `json.RawMessage`，失败通过 `interface{ HTTPStatus() int }` 读取实际状态，禁止原样返回内部错误。

实现要点：
- `build()` 期间检查 `MCPTool.Name` 全局唯一性；若重复或端点 `Policy == contract.PolicyUnset`，`Build()` 直接返回错误（`GGO004` + 启动 Fail-Closed）。
- 内部 `endpointInvoker` 封装通过 `s.authGate` + `postAuthMws` + `plan.bind` + `fn` 的调用链（或直接构造经 `core/spi.Middleware` 包装的 `spi.Invoker`），确保 `Principal`、权限校验、请求体校验、超时、panic 恢复与审计日志行为与 HTTP 路径完全一致。

#### 3.3.2 `contrib/mcp` 运行时 MCP Server 与 A2A Agent Card

包名采用 `runtimemcp` 以符合 lint 的 ST1003 包名约束，导入路径保持不变。

`contrib/mcp` 为独立 Go 模块（依赖 `core` 与 `github.com/modelcontextprotocol/go-sdk`），支持挂载至 `(*httpx.Server).Mount`（Streamable HTTP/SSE）或经 `RunStdio` 运行：

```go
package runtimemcp // import path: github.com/RunningShrimp/ggo/contrib/mcp

type AgentCardSpec struct { URL, Description string }
// 由已经通过授权的业务处理器持有，异步任务不得绕开 EndpointInvoker。
type TaskBridge interface {
    Submit(ctx context.Context, tool string, input json.RawMessage) (string, error)
}

type Option func(*config) error

func WithServer(srv *httpx.Server) Option
func WithName(name string) Option
func WithVersion(version string) Option
func WithMiddlewares(mws ...spi.Middleware) Option // 复用统一 Tower 风格 Middleware
func WithAuthExtractor(fn func(ctx context.Context, r *http.Request) (contract.Credentials, error)) Option
func WithAgentCard(card AgentCardSpec) Option // 可选启用 /.well-known/agent.json
func WithMaxInputBytes(n int64) Option        // 默认 256 KiB
func WithCallTimeout(d time.Duration) Option  // 默认 30s

type Server struct{ /* unexported */ }

// NewServer 启动期单遍遍历 srv.Endpoints()，过滤 MCPTool != nil 的端点并预编译 JSON Schema。
// 任何受保护端点缺失 Authenticator 或策略为 PolicyUnset，立即返回 error。
func NewServer(opts ...Option) (*Server, error)

// Handler 返回支持 Streamable HTTP 的 http.Handler，须经 httpx.Server.Mount 显式声明鉴权策略挂载。
func (s *Server) Handler() http.Handler

// AgentCardHandler 返回只读预编译的 /.well-known/agent.json 处理器。
func (s *Server) AgentCardHandler() http.Handler

// RunStdio 以 stdio 传输启动（适合本地进程内受信任 Agent 集成）。
func (s *Server) RunStdio(ctx context.Context) error
```

**零鉴权绕过铁律**：
- 每次 `CallTool` 执行时，构造 `spi.CallMeta{Transport: "mcp", Operation: tool.Name, Metadata: headers, Principal: principal, TraceParent: tp}`，调用 `invoker(callCtx, meta, reqBytes)`。
- **不接受**来自工具参数 JSON 内部的 `user_id`/`tenant_id`/`role` 作为身份凭证；`Principal` 只能由传输层 `Authenticator` 从受信任的请求头/元数据/stdio 会话上下文校验得出。
- 预编译的 JSON Schema 仅在 `NewServer` 内使用一次反射（逻辑对齐 `contrib/openapi/openapi.go` 的 `schemaBuilder`，提取共享策略以避免语义漂移）；热路径零反射（符合 `P6`）。
- 若启用 `WithAgentCard`，启动期生成不可变 JSON：仅列出 `MCPTool != nil` 的能力摘要、鉴权方案类型（不泄露密钥/内部路由）与调用端点 URL。若需要异步长周期 A2A 任务执行，通过窄接口 `TaskBridge` 委托给 `kit/jobs`、`Temporal` 或 `Restate`，不内置自研状态机引擎。

#### 3.3.3 `ggo docs --otel-weaver` Telemetry Schema 导出

`cmd/ggo/internal/weaver` 提供 `Registry(raw any, eps []contract.Endpoint) ([]byte, error)` 和 `Manifest`。在 `cmd/ggo/commands.go` 的 `cmdDocs` 中新增 `--otel-weaver` 标志（默认 `false`，保持既有行为 100% 兼容）：
- 读取 OpenAPI 快照 / `EndpointMeta` 与规范化的低基数属性清单（`http.request.method`、`http.route`、`http.response.status_code`、`rpc.system`、`rpc.service`、`rpc.method`、`gen_ai.system`、`gen_ai.request.model`、`gen_ai.usage.input_tokens`、`gen_ai.usage.output_tokens`）；
- 生成 `<out>/telemetry/manifest.yaml` 与 `<out>/telemetry/registry.yaml`（符合 OpenTelemetry Weaver Registry schema 约定）；
- 与 Stage 2 `GGO014` 协同：若快照或代码中检出高基数属性（如将 `user_id`/`order_id` 直接放入指标标签），以退出码 `1` 拒收；
- 若额外传入 `--weaver-check`，查找外部 `weaver` 二进制执行 `weaver registry check -r <out>/telemetry`；`weaver` 不在 `PATH` 时返回退出码 `3`。

#### 3.3.4 可选 `contrib/ai` LLM 客户端观测与 SSE 取消级联

`contrib/ai` 为独立 Go 模块（依赖 `core`、`go.opentelemetry.io/otel/metric`、`go.opentelemetry.io/otel/trace`），供应商中立（兼容 OpenAI/Anthropic/Gemini/本地 vLLM 任意 `http.RoundTripper` 或流式客户端）：

```go
package aiobs // import path: github.com/RunningShrimp/ggo/contrib/ai

type CostEstimator func(model string, inputTokens, outputTokens int64) (usdMicros int64)

type Usage struct {
	System       string
	Model        string
	InputTokens  int64
	OutputTokens int64
	TTFT         time.Duration
	Duration     time.Duration
	Retries429   int
	FinishReason string
    Prompt, Completion string `json:"-"` // 仅显式提供且启用 WithCapturePrompts 时可限长写入 Span，禁止进入指标与错误
}

type Option func(*config) error

func WithMeterProvider(mp metric.MeterProvider) Option
func WithTracerProvider(tp trace.TracerProvider) Option
func WithCostEstimator(fn CostEstimator) Option
func WithCapturePrompts(on bool) Option // 默认 false（Fail-Closed P8：禁默认落盘/上报原文）
func WithMaxRetries(n int) Option       // 默认 2；上限 5

type Instrumentor struct{ /* unexported */ }

func NewInstrumentor(opts ...Option) (*Instrumentor, error)

// RecordUsage 输出 OTel GenAI 语义指标（gen_ai.client.token.usage、TTFT 直方图、429 重试计数与成本计数）。
func (i *Instrumentor) RecordUsage(ctx context.Context, u Usage, err error)

// StreamToSSE 将上游 LLM Token 流桥接到 Stage 0 的 httpx.WriteSSE。
// 客户端断开连接或 ctx 取消时，立即 cancel 上游 ctx 并确保 close(upstream)，阻断后续 Token 计费。
func (i *Instrumentor) StreamToSSE(
	ctx context.Context,
	w http.ResponseWriter,
	model string,
	open func(ctx context.Context) (<-chan httpx.SSEEvent, func() Usage, error),
) error
```

**取消级联保证（`P7`）**：
- `StreamToSSE` 基于请求 `ctx` 派生子 `upCtx, cancel := context.WithCancel(ctx)`，`defer cancel()` 在任何返回路径（包括客户端 EOF、flush 失败、`http.ResponseWriter` 写错误、首包超时）立即触发取消，中断上游 `http.Request` 连接。
- 严格禁用全局 `otel.GetMeterProvider()` / `otel.GetTracerProvider()` 隐式读取（保持与 `contrib/obs/otel` 一致的无全局状态设计）。

---

### 3.4 量化 AI Eval v3（`evals/tasks_v3.json`）

#### 3.4.1 任务集扩展（在保留 v2 13 题不变基础上新增 4 类任务）

| 类别 | 示例任务 ID | 场景 | 闭环验证工具 |
|---|---|---|---|
| `multi-service-debug` | `T11a` / `T11b` | 跨 `order-svc` → `inventory-svc` W3C `traceparent` 断链与超时传播缺陷定位修复 | `ggo_smoke_call` + `ggo_trace_inspect` |
| `distributed-bug-replay` | `T12a` / `T12b` | 幂等键缺失导致的重复扣款与 Outbox 重试乱序复现修复 | `ggo dev` 夹具 + 行为测试 + `GGO010`–`014` |
| `closed-loop-runtime` | `T13a` / `T13b` | 依赖实时 `/debug/traces` 识别高延迟 N+1 SQL Span 与 500 根因并最小化修复 | `ggo_smoke_call` + `ggo_trace_inspect` |
| `mcp-auth-parity` | `T14a` / `T14b` | 使用 `WithExposeMCPTool` 暴露业务端点并验证未认证/越权调用均被 `contrib/mcp` 拒绝（401/403） | `contrib/mcp` 集成测试 + `ggo_check` |

#### 3.4.2 修复 `REQ-SEC-014` 违规密度打平指标

在 `evals/baseline-v2.md` 的 65 对配对评测中，`harness-on` 与 `harness-off` 的 `GGO*` 违规数实际为 **1 vs 1**（`0.3246` = `1/3,081` vs `0.3212` = `1/3,113`），仅因 `harness-on` 少改 32 行代码产生 `0.0034` 的严格不等式假失败。`evals/summarize.py` v3 引入**双门禁 + 精确统计报告**：

1. **主门禁 `violations_per_task`**：`Σviolations / N_samples`，要求 `on <= off`（零回归），且目标区间满足统计不劣或显著更低。
2. **副口径 `violation_density`（带平局容差 `tie_epsilon`）**：`Σviolations * 1000 / Σchanged_lines`，仅当 `abs(on - off) > tie_epsilon`（默认 `0.05` 或两样本均 `<= 1` 条总违规时触发平局标注 `tie`）才判定方向性胜负，并同步输出**双侧 Fisher 精确检验 / Bootstrap 95% 置信区间**。
3. **新增诊断列**：`compile_errors`、`capped_rate`、`trace_tool_calls_median`、`smoke_call_success_rate` 与 `pass_at_1` 的配对 **McNemar 检验 p-value**、`tokens_median`/`seconds_median` 的 **Wilcoxon 符号秩检验 p-value**。
4. **向后兼容**：`evals/tasks_v2.json`、`evals/baseline-v2.md` 与 `evals/PROTOCOL.md` v2 段落保持原样冻结不篡改；v3 汇总经 `--protocol v3` 开关显式启用。
5. **评测沙箱隔离**：并发 `--workers` 运行 `ggo mcp` 工具时受益于 `REQ-V2-S3-007` 的每用户 `GOCACHE`，杜绝临时缓存交叉污染。

---

## 4. 受影响文件清单与向后兼容/迁移策略

| 模块 / 路径 | 变更类型 | 说明 | 向后兼容策略 |
|---|---|---|---|
| `core/httpx/router.go` | 修改 | 新增 `MCPToolMeta`、`EndpointMeta.MCPTool`、`WithExposeMCPTool`、`EndpointInvoker` | 新字段默认 `nil`，既有端点与 `Endpoints()` 调用方零改动 |
| `kit/obs/obs.go` | 修改 | 提取同包内部 `isSensitive`/`isSensitiveVal`/`scrubAny` 复用；迁移至 Stage 0 下沉的 `core/contract` 上下文键 | 公开 API 不变 |
| `kit/obs/tracebuffer.go` | 新增 | `TraceBuffer`、`SpanRecord`、`TraceQuery`、`NewTraceBuffer` | 纯新增，默认不启用 |
| `kit/obs/admin.go` | 修改 | 新增 `WithTraceBuffer` 及 `GGO_DEV_TRACE_INSPECT=1` + 纯 loopback 双锁门控 | 未设环境变量时行为与 `v0.6-rc` 完全一致 |
| `contrib/obs/otel/tracebuffer.go` | 新增 | `NewTraceBufferProcessor` 薄 `sdktrace.SpanProcessor` 适配器 | 未挂载时零开销 |
| `contrib/obs/otel/go.mod` | 修改 | 按宪法 §2 可选引入 `github.com/RunningShrimp/ggo/kit` | `GOWORK=off` 与根 `go.work` 同步校验 |
| `contrib/mcp/` | 新增模块 | 独立 `go.mod`：运行时 MCP Server、Schema 编译、`spi.Invoker` 调度、可选 A2A Agent Card | 完全 opt-in，不影响未引入服务 |
| `contrib/ai/` | 新增模块 | 独立 `go.mod`：OTel GenAI 指标与 `StreamToSSE` 取消级联 | 完全 opt-in，不影响未引入服务 |
| `cmd/ggo/main.go` | 修改 | 注册 `ggo dev` 子命令；`cmdDocs` 增加 `--otel-weaver` / `--weaver-check` | 既有 9 个子命令与退出码 `0/1/2/3` 语义不变 |
| `cmd/ggo/commands.go` | 修改 | `cmdDocs` 接入 Weaver registry 导出 | 默认不生成 `telemetry/`，仅传标志时产出 |
| `cmd/ggo/internal/dev/` | 新增 | `ggo.dev.yaml` 解析、Podman 编排、Aspire 面板、双栈端口探测、进程组 runner | 新包 |
| `cmd/ggo/internal/weaver/` | 新增 | 从 OpenAPI/`EndpointMeta` 生成 Weaver YAML 与 `GGO014` 基数核验 | 新包 |
| `cmd/ggo/mcp/tools.go` | 修改 | 注册 `ggo_trace_inspect`、`ggo_smoke_call`；修复每用户 `GOCACHE` | 既有 5 个 MCP 工具入参/出参零破坏 |
| `cmd/ggo/mcp/runtime_tools.go` | 新增 | `validateLoopbackURL`、SSRF 加固 `http.Client`、`ggo_trace_inspect`、`ggo_smoke_call` | 新文件 |
| `evals/tasks_v3.json`、`evals/summarize.py` | 新增/修改 | 新增 Eval v3 题集与 `--protocol v3` 双门禁/统计检验 | v2 文件保持冻结不可变 |
| `go.work`、`scripts/ci_local.sh` | 修改 | 纳入 `contrib/mcp`、`contrib/ai` 与 `GOWORK=off` 逐模块校验 | 保持全工作区统一门禁 |

---

## 5. 失效模式与 Review Focus

| 编号 | 失效模式 / 安全隐患 | 根因与后果 | 强制防线 | 对应锚定测试 |
|---|---|---|---|---|
| **H-1** | `/debug/traces` 误在生产开启或泄露凭证/PII | 仅靠单一环境变量或复用私网 IP 校验导致内存 Span 被内网横向抓取并暴露 `Authorization`/`Cookie`/Bearer | 双锁门控（`GGO_DEV_TRACE_INSPECT=1` 且纯 loopback 且非 `allowPublicBind`）；入队期复用 `obs.go` 全量脱敏；响应加 `Cache-Control: no-store` | `TestAdminTraceBufferDualGateFailClosed`、`TestTraceBufferRedactsSecretsAndBearer` |
| **H-2** | `ggo_smoke_call` SSRF 攻击 | LLM 被提示词注入后请求 `http://169.254.169.254/latest/meta-data/`、`http://[::ffff:169.254.169.254]/`、借助 DNS rebinding、HTTP 302 跳转或 `HTTP_PROXY` 穿透内网 | 字面量 loopback + `netip.Addr.Unmap().IsLoopback()`；`localhost` 硬编码拨号 `127.0.0.1`/`::1`；`Proxy: nil`；`CheckRedirect` 禁重定向；禁 `Host` 头覆写 | `TestSmokeCallBlocksSSRFVectors`（覆盖元数据 IP、mapped IPv6、302 跳转、代理环境变量、userinfo、`file://`） |
| **H-3** | 运行时 `contrib/mcp` 绕过 `GGO004` 鉴权与权限校验 | MCP Handler 直接调用业务函数 `fn` 而跳过 `authGate`/限流/校验，或信任工具 JSON 参数里的 `user_id`/`tenant_id` | 强制经 `Server.EndpointInvoker` 走完整 `spi.Invoker` 管线；`NewServer` 拒绝 `PolicyUnset` 端点；`Principal` 仅由传输层 `Authenticator` 签发 | `TestContribMCPAuthAndPermParity`、`TestContribMCPRejectsSpoofedParams` |
| **H-4** | `ggo dev` 僵尸子进程与 RuoYi 陈旧 IPv4 `:8080` 监听器 | 退出时未杀进程组导致子进程孤儿占端口；旧 IPv4 进程存留使新进程静默仅绑 IPv6 | `Setpgid: true` + `SIGTERM` → 超时 `SIGKILL`；启动前双栈（`tcp4` + `tcp6`）端口冲突预检 fail-fast | `TestDevRunnerKillsProcessGroupOnCancel`、`TestDevCheckPortsDetectsIPv4StaleListener` |
| **H-5** | `TraceBuffer` 高并发/超大载荷 OOM 与锁争用 | 未限制单 Span 属性数量/字节或总字节数，压测期内存暴涨或持锁阻塞业务热路径 | `maxSpans`/`maxBytes`/`ttl`/`maxAttrsPerSpan`/`maxAttrValueBytes` 四重上限；`OnEnd` 仅内存写入无 I/O；`-race` 并发压测零竞态 | `TestTraceBufferBoundedEvictionAndRace`、`TestTraceBufferTTLAndDroppedCounter` |
| **H-6** | LLM SSE 客户端断开未级联取消上游调用 | `WriteSSE` 写失败或客户端断连后上游 LLM goroutine 继续读取流式 token，产生持续计费与 goroutine 泄漏 | `StreamToSSE` 派生 `upCtx, cancel` 并在所有退出路径 `defer cancel()` 立即中断上游请求；`goleak` 确认零泄漏 | `TestAIStreamToSSECancelsUpstreamOnDisconnect` |
| **H-7** | 多用户共享 `/tmp/ggo-mcp-gocache` 引发投毒/权限冲突 | 固定可预测 `/tmp` 路径被其他本地用户预建符号链接或设为只读 | 改为 `os.UserCacheDir()` 兜底 `ggo-mcp-gocache-<uid>`，`os.Lstat` 拒符号链接并校验 UID 与 `0o700` 权限 | `TestUserGoCacheDirRejectsSymlinkAndForeignOwner` |
| **H-8** | `ggo_trace_inspect` 破损 JSON 截断或 `contrib/ai` 误报 Prompt 原文 | 按字节截断输出导致 Agent 解析 JSON 崩溃；LLM 观测默认将用户敏感 Prompt 写入 OTel Span 属性 | 复用 `trimSlice` 结构化二分截断；`contrib/ai` `WithCapturePrompts` 默认 `false`（Fail-Closed） | `TestTraceInspectStructuredTruncation`、`TestAIInstrumentorOmitsPromptByDefault` |

---

## 6. 任务拆解与验证计划（DoD）

| 任务 ID | 需求映射 | 模块 | 核心交付物 | 验收测试 / 命令（DoD） |
|---|---|---|---|---|
| `S3-T1` | `REQ-V2-S3-004` | `kit/obs` | 抽出复用脱敏函数；实现 `TraceBuffer`、`NewTraceBuffer`、`/debug/traces` 双锁门控 | `cd kit && go test -race -run "TestTraceBuffer\|TestAdminTraceBuffer" ./obs/...` |
| `S3-T2` | `REQ-V2-S3-004` | `contrib/obs/otel` | `NewTraceBufferProcessor` 薄 `SpanProcessor` 适配及 `go.mod` 更新 | `cd contrib/obs/otel && GOWORK=off go test -race ./...` |
| `S3-T3` | `REQ-V2-S3-007` | `cmd/ggo/mcp` | `userGoCacheDir()` 修复共享 `/tmp/ggo-mcp-gocache` | `cd cmd/ggo && go test -race -run TestUserGoCacheDir ./mcp/...` |
| `S3-T4` | `REQ-V2-S3-005`、`REQ-V2-S3-006` | `cmd/ggo/mcp` | `ggo_trace_inspect`、`ggo_smoke_call`、SSRF 门卫、OpenAPI 契约比对、`trimSlice` 截断 | `cd cmd/ggo && go test -race -run "TestTraceInspect\|TestSmokeCall" ./mcp/...` |
| `S3-T5` | `REQ-V2-S3-001`–`003` | `cmd/ggo` | `internal/dev`、`ggo dev` CLI（`ggo.dev.yaml`、Podman 容器复用、Aspire `:18888`、双栈端口预检、进程组 SIGTERM） | `cd cmd/ggo && go test -race ./internal/dev/...`；Podman 冒烟测试验证拉起 `postgres`+Aspire+`order-svc` 并在 `:18888` 与 `/debug/traces` 见 Trace |
| `S3-T6` | `REQ-V2-S3-008` | `core/httpx` | `MCPToolMeta`、`WithExposeMCPTool`、`EndpointInvoker` 及唯一性/策略检查 | `cd core && go test -race -run TestExposeMCPTool ./httpx/...`；确认 `core/` 仍零第三方依赖 |
| `S3-T7` | `REQ-V2-S3-008`、`REQ-V2-S3-009` | `contrib/mcp` | 新模块 `contrib/mcp`、`spi.Invoker` 管线调度、可选 `/.well-known/agent.json` 与 `TaskBridge` | `cd contrib/mcp && GOWORK=off go test -race ./...`（含 401/403 越权与伪造参数测试） |
| `S3-T8` | `REQ-V2-S3-010` | `cmd/ggo` | `ggo docs --otel-weaver` / `--weaver-check` 与高基数属性拦截 | `cd cmd/ggo && go test -race -run TestDocsOTelWeaver ./...`（含 `weaver` 缺失退出码 `3` 测试） |
| `S3-T9` | `REQ-V2-S3-011` | `contrib/ai` | 新模块 `contrib/ai`、OTel GenAI 语义指标、`CostEstimator`、`StreamToSSE` 取消级联 | `cd contrib/ai && GOWORK=off go test -race ./...`（含断连取消与默认不采 Prompt 测试） |
| `S3-T10` | `REQ-V2-S3-012` | `evals/` | `evals/tasks_v3.json` 校准夹具、`summarize.py --protocol v3` 双门禁与统计学检验；同步更新 `evals/PROTOCOL.md` | `python3 evals/verify_fixtures.py --tasks evals/tasks_v3.json` 全过；`python3 evals/summarize_test.py` 覆盖平局容差/Fisher/McNemar 自测 |

**Stage 3 整体放行门禁（DoD）**：
1. `bash scripts/ci_local.sh`（覆盖含 `contrib/mcp`、`contrib/ai` 在内的全部 `go.work` 模块与 `GOWORK=off`）全绿，含 `gofmt`、`vet`、`golangci-lint`、`make audit`、`check_vuln.sh`。
2. 真实 rootless Podman 端到端冒烟：单命令 `ggo dev` 拉起依赖 + Aspire `:18888` + 双示例服务，`ggo_smoke_call` 命中下游并返回关联跨服务 Span。
3. Eval v3 配对评测（`--protocol v3`）证明 `harness-on` 相对 `harness-off` 在 `pass_at_1`、`rework_rate`、`tokens_median` 与 `violations_per_task` 上达成正向 ROI，且完整披露统计检验 p-value 与置信区间。
4. 五模块非测试 Go LOC 实测不超过宪法修订案 A-3 上限，无新增 `GGO001`–`GGO014` 未裁决违规。

---

## 7. 明确不做清单（Explicit Non-Goals）

1. **不支持 Docker daemon 特权模式或自研容器运行时**：`ggo dev` 仅驱动标准 rootless `podman` CLI，不引入 `testcontainers`/Docker SDK 到运行时或 `core/`/`kit/`。
2. **不自研可观测存储或 UI 面板**：Trace/Metrics/Logs 可视化直接复用独立 Aspire OTLP 面板容器，生产环境对接企业既有 OTel Collector / Prometheus / Tempo。
3. **不自研 LLM 编排框架或持久化工作流引擎**：`contrib/ai` 仅提供薄观测与 SSE 取消级联；多步持久化 Agent 循环委托 `kit/jobs`、Temporal 或 Restate。
4. **不将运行时 MCP 变为鉴权后门**：拒绝提供“跳过 `authGate` 直接调用内部 handler”的调试模式；本地调试同样经 `EndpointMeta` 与 `spi.Invoker` 管线。
5. **不向 `core/` 或 `kit/` 引入 MCP SDK、AI SDK、OTel SDK 或 YAML/Podman 依赖**：所有第三方生态能力严格隔离在 `cmd/ggo` 与独立 `contrib/*` 模块中。
6. **不覆盖或篡改 Eval v2 历史基线**：`evals/tasks_v2.json` 与 `evals/baseline-v2.md` 作为 `v0.6-rc` 历史证据永久只读保留。
7. **不将 `/debug/traces` 用于生产分布式采样或长期留存**：`TraceBuffer` 仅服务本地开发闭环与 loopback 诊断，生产严禁依赖其作为追踪后端。
