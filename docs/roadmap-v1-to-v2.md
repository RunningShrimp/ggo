# gGo v1.0 → v2.0 战略演进路线图（企业级与分布式微服务）

> [!NOTE] v1.7.0 架构瘦身同步说明
> 本文保留 Stage 0–3 历史规划与验收记录。自 `v2.0` 工作区收敛起，总模块数已从 31 → 24 精简至 **9 模块**（移除根 `.` 与 `contrib/resilience/sentinel`，`contrib/openapi` 下沉至 `kit/openapi`，合并 `contrib`、`contrib/obs`、`contrib/nacos` 与单一 `examples` 模块；同时移除 `core/spi` 未消费的 `IdempotencyStore`/`FlagEvaluator` 与 `ggo dev`）。最新权威 API 见 [core-api-spec.md](core-api-spec.md) 与 [contrib/CATALOG.md](../contrib/CATALOG.md)。

- 状态：已验收（Stage 0–3 实施完成并以 `v1.6.0` 收口，Go 模块沿用 `v1.x` 零破坏导入路径；修订案 A-1/A-2/A-3 全部落盘，Eval v3 实测与天花板饱和说明见 `evals/PROTOCOL.md`）
- 基准版本：`v0.6.0-rc`（原 19 模块 → 现 31 模块 `go.work`，模块路径 `github.com/RunningShrimp/ggo`，Go `1.26.0` minimum / `1.27.5` toolchain，容器运行时 `podman`）
- 上游依据：2026-12-27 五维度专项调研（内核与 SPI 审计、路线图与 Harness 缺口、Go 微服务框架对标、跨语言企业框架对标、中间件适配经济学）
- 详细规格入口：[SDD v2 Stage 0–3 设计索引](sdd/v2/README.md)

---

## 1. 现状基线（`v0.6.0-rc` / 19-Module `go.work`）

### 1.1 仓库与代码量实测基线

当前仓库已完成 v0.5 SDD 拆分，全部 19/19 本地硬门禁（`bash scripts/ci_local.sh`）通过：

| 模块 / 层级 | 定位 | 依赖规则 | 非测试 Go LOC |
|---|---|---|---:|
| `core/` (`contract`/`spi`/`host`/`httpx`) | 零依赖微内核 | 仅 Go 标准库 | 2,774–2,800 |
| `kit/` (`auth`/`config`/`data`/`jobs`/`obs`/`resilience`) | 企业级纯标准库工具包 | 仅 `core` + 标准库（禁跨 `kit` 依赖） | 2,298 |
| `analyzer/` (`GGO001`–`GGO009`) | 单遍 `go/analysis` 门禁 | `x/tools` 隔离，禁入运行时 | 1,097 |
| `cmd/ggo/` (CLI + 官方 MCP SDK) | Headless 工具链与 MCP | 依赖 `analyzer` + `modelcontextprotocol/go-sdk` | 1,450 |
| `testkit/` | 内存级零端口测试底座 | 仅 `core` + 标准库 | 350 |
| **五模块合计** | 框架本体 + Harness | — | **7,969** |
| **11 个 `contrib/*` 模块** | 独立生态适配器 | 各自独立 `go.mod`，仅依赖 `core` | **5,410** |

11 个已交付 `contrib/*`：`auth/oidc`、`broker/nats`、`config/nacos`、`config/yaml`、`data/pgx`、`obs/otel`、`obs/prom`、`openapi`、`registry/nacos`、`resilience/redis`、`transport/grpc`。

### 1.2 已验证的 AI 原生护城河（`evals/baseline-v2.md`）

130 样本配对评测（13 任务 × 5 轮，`GLM-5.3-flash`，`--thinking off`，0 错误/429）：

| 指标 | `harness-on` | `harness-off` | 变化 |
|---|---:|---:|---:|
| `pass_at_1` | **0.8923** (58/65) | 0.8154 (53/65) | **+7.69 pp** |
| `tokens_median` | **83,090** | 95,389 | **−12.9%** |
| `seconds_median` | **39.7 s** | 45.9 s | **−13.5%** |
| `rework_rate` | **0.1231** | 0.2154 | **−42.9%** |
| `violation_density` | 0.3246 (1/3,081L) | 0.3212 (1/3,113L) | +0.0034（1 vs 1 持平） |

### 1.3 3 项 GA 放行阻塞与 10 个代码审计结构性裂口

**3 项 RC → GA 阻塞（来自 [v1.0-rc-release-checklist.md](sdd/v1.0-rc-release-checklist.md)）：**
1. `REQ-SEC-014`：`violation_density` 1 vs 1 持平，因变更行数少 32 行导致严格 `<` 差 `0.0034`（需在 Eval v3 中补齐 `violations_per_task` 并行口径）。
2. `REQ-ECO-011`：`examples/interop-nacos-java` 仅跑在 `httptest.Server` 协议模拟器上，未对接真实 Nacos Server + JVM Spring Cloud Alibaba 进程。
3. `REQ-SEC-012`：`core/httpx` 性能基线在 Apple M4 上受 P/E 核抖动影响触发 `<1.10` ns/op 失败（allocs 恒定 53/11/21、`B/op` 恒定），需隔离 Linux CI 宿主复验。

**10 个必须在 v1.0 冻结前正视的代码审计裂口：**
1. **鉴权 SPI 强耦合 HTTP**：`core/contract/auth.go` 中 `AuthVerifier.Verify` 绑定 `*http.Request`，迫使 `contrib/transport/grpc` 每次 RPC 伪造 `&http.Request`。
2. **上下文键错位导致包污染**：`RequestID`/`TraceID` 访问器放在 `core/httpx/trace.go` 而非 `core/contract`，导致 `kit/obs` 与 `kit/jobs` 被迫依赖整个 HTTP 路由包。
3. **OTel `traceID` 管线顺序缺陷**：`core/httpx/middleware.go` 的 `requestIDMw` 在 `preAuthMws`（`otel.Middleware()`）之前提取 `traceID`，根 Span 访问日志与错误响应的 `trace_id` 为空。
4. **`Host` 摘流与 Worker 停机缺陷**：`kit/obs/admin.go` 的 `/readyz` 未联动 `Host.Ready()`（且 `examples/cmd/order-svc` 漏传 `HealthRunner`）；`core/host/host.go` 先调 `RoleWorker.Drain` 再 `cancelComp()`，导致拉取型 Worker 易阻塞至超时。
5. **多协议注册与服务发现断链**：`contrib/registry/nacos/nacos.go` 仅注册 `endpoints[0]`，HTTP+gRPC 双协议服务丢失第二端点；`spi.Discovery` 在全框架中零消费者。
6. **`core/httpx` 非 REST 刚性限制**：硬编码 `WriteTimeout` 且缺 TLS/mTLS、`net.Listener`、`h2c`、按路由体大小限制与 SSE/流式助手；`Raw()` 仅接受单 Verb，阻碍挂载 ConnectRPC/GraphQL/遗留 Gin 子路由；无 `Group.UsePostAuth` 与端点扩展元数据。
7. **Broker 与 Outbox 未达生产级**：`contrib/broker/nats` 使用 Core NATS（at-most-once，非 JetStream）；`Inbox`/`OutboxStore` 锁死在 NATS 包内；`spi.Message` 缺 CloudEvents 字段、`ConsumerGroup` 与 `Ack`/`Nack`。
8. **多模块发布隐患与 TCK 缺失**：11 个 `contrib/*/go.mod` 均含本地 `replace`（外部 `go get` 隐患），且 `examples/go.mod` 与 `examples/interop-nacos-java/go.mod` 仍固定 `v0.0.0`；`nacos-sdk-go/v2` 通过 `tjfoc/gmsm` 拉入 `genproto@2019` 污染根 `go.work`；缺少共享契约测试套 `testkit/spitest`。
9. **大规模微服务 Harness 盲区**：`ggo delta` 不解析 `$ref`（DTO 破坏性变更漏报）；`ggo docs` 在 `llms.txt >= 4KB` 硬失败；`GGO004`/`006`/`007` 未覆盖 gRPC/MQ/OTel 及分布式反模式；`ggo check`/`map`/`mcp` 不支持 `go.work` 多模块与跨服务拓扑。
10. **LOC 上限已饱和**：`core/` 2,800/2,800（剩余 **0 LOC**），`kit/` 2,298/2,300（剩余 **2 LOC**），扩展微服务 SPI 前需按宪法修订案 A-1 重新校准。

---

## 2. 竞品对标与超越战略（2025–2026）

### 2.1 横向对标矩阵

| 框架 / 栈 | 核心长板（应吸收） | 结构性短板（超越切口） | gGo 的超越方案 |
|---|---|---|---|
| **Go-Kratos** | 统一 HTTP/gRPC 中间件 + 客户端 `Selector` (`p2c`/`wrr`/过滤) | `google/wire` 已于 2025-08 归档；`protoc` 链繁琐；`contrib` 版本地狱 | 显式 `GGO008` 函数选项 + `host.Suite` + **ConnectRPC 原生挂载 `net/http`** + 可诊断 `Selector` + 同步发版 BOM |
| **Go-Zero** | 开箱即用弹性 + 缓存单飞 + `mcp-zero` | 全局 90% CPU 负载卸载误杀与 K8s 重启风暴；专有 `.api` DSL 锁定 | 并发/租户/预算感知限流 + 纯 Go/OpenAPI 3.1 + 可插拔 `spi` |
| **CloudWeGo (Kitex/Hertz)** | `Suite` 选项包、泳道、Mixed Retry、LLM 流式 `ctx.Cancel` 级联 | `cwgo` 已归档；Netpoll 不支持 Windows 且 >1MB 载荷内存尖刺；复杂度极高 | 零反射零 `unsafe` 启动期编译（`GGO009`）+ 标准库 `net/http` SSE/取消级联 + Ambient Mesh 兼容泳道 |
| **Encore.go** | 闭环 `encore mcp`（改代码 → 运行 → 查实时 Trace/Schema）、本地零配置编排 | 私有静态编译器破坏 `go build`；深度 SDK 锁定；存量 K8s 难落地 | **`ggo dev`（Podman DevServices + Aspire 面板）+ 运行时 MCP 闭环**，100% 标准 `go build` |
| **GoFr** | `app.EnableMCP`、`AddLLM` 自动 Token 指标、Mock 容器 | 强封装导致 `pgx`/HTTP 调优漏抽象 | 坚持 `contrib/data/pgx` 式“薄封装 + 原生句柄逃生舱”，可选 `contrib/ai` 与 `contrib/mcp` |
| **Spring Boot 4 / Alibaba / Dubbo 3** | 5 分钟 Starter 上手、Actuator 规范、Nacos/Sentinel/Triple 异构互通 | 运行时反射与黑盒 AutoConfig 难以静态推理；启动与内存重 | **`ggo add` 显式代码装配 + `kit/defaults` + `analyzer` 静态强制治理** |
| **Quarkus / .NET Aspire** | Podman DevServices、构建期增强、独立 OTLP 面板（`:18888`） | 跨栈或重构建期字节码引擎 | 复用 **rootless Podman + 独立 Aspire OTLP 容器**，Go 原生秒级编译运行 |
| **Rust Tower** | 跨传输 `Service`/`Layer` 中间件代数 | — | 在 `core/spi` 引入轻量 `CallMeta` + `Invoker` + `Middleware` 统一 HTTP/gRPC/Connect/MQ/Jobs |

### 2.2 gGo 的差异化超越命题

不与 CloudWeGo 卷私有网络库（Netpoll），也不与 Go-Zero 卷专有 DSL。gGo 的核心壁垒是：

> **零魔法企业级微内核 + 单一事实契约（SSOT）+ 静态与运行时双闭环 AI Harness**
> 1. **一份强类型 Go 契约（`EndpointMeta`）→ 多端导出与守卫**：REST HTTP + ConnectRPC/gRPC + OpenAPI 3.1 + 多语言 SDK + 分层 `llms.txt` + **运行时 MCP Tool / A2A Agent Card** + OTel Weaver Telemetry Schema。
> 2. **比 Spring 更快接入，却零黑盒反射**：`ggo add <contrib>` 生成可读的显式装配代码，安全/并发/边界缺陷在 CI 与 AI 内环 <1 秒静态拦截。
> 3. **比 Encore 更开放的本地分布式闭环**：`ggo dev`（rootless Podman + Aspire OTLP 面板）+ `ggo_trace_inspect` / `ggo_smoke_call`，全程不破坏标准 `go build` 与企业既有 K8s/Istio/Nacos 栈。

---

## 3. 中间件极速兼容战略（三层零摩擦适配矩阵）

汲取 **Go CDK (`gocloud.dev`)** 的教训（`blob` 等语义一致接口成功；`pubsub`/`docstore` 强行最小公约数导致语义泄漏）与 **Watermill** 的经验（构造期保留原生驱动配置，应用边界统一消息路由与中间件），确立三层适配原则：

| 层级 | 适用原则 | 代表组件与接入方式 | 维护策略 |
|---|---|---|---|
| **Tier 1：直接透传层（Zero Adapter）** | 符合 Go 标准接口或语义高度差异化的客户端，**严禁最小公约数封装** | `http.Handler`/Chi/CORS/`otelhttp`、`database/sql`/`sqlc`/`gorm`/`ent`、`go-redis` 数据操作、`river`、`temporal`/`restate`、`slog.Handler`；通过 `host.NewFuncComponent`、`host.NewWorkerTransport`、`httpx.Server.Mount` 4–5 行接入生命周期与鉴权 | 只维护核心插槽 + 集成配方文档 |
| **Tier 2：薄 SPI 适配器 + TCK** | 内核直接消费窄端口且存在易错生产不变量（Fail-Closed、Panic 回滚、有序摘流） | 现有 11 个 `contrib/*` + 规划 `transport/connect`、`broker/kafka` (`franz-go`)、`config/k8s`、`registry/etcd`、`resilience/sentinel`、`flags/openfeature`；黄金样板参照 `contrib/data/pgx`（薄生命周期 + 暴露 `Pool()`/`TxFromContext`） | 全部必过 `testkit/spitest` 6 套契约测试 + `GOWORK=off` 校验 |
| **Tier 3：高杠杆生态桥接包** | 用 4 个薄桥撬动 50+ 中间件，避免维护数十个厂商 SDK | ① `contrib/broker/watermill` + CloudEvents（解锁 Kafka/RabbitMQ/SQS/JetStream/SQL Outbox）；② `contrib/config/koanf`（解锁 Consul/Vault/Etcd/S3/TOML/HCL）；③ Java/Spring Cloud Alibaba/Dubbo Triple 互通包（Nacos 多端点 + Sentinel + W3C）；④ Gin/Echo/Chi 绞杀者双向挂载 | 由 `contrib/CATALOG.md` 分级治理（Core / Interop / Experimental） |

**新中间件接入 SLA 目标**：借助 `ggo gen adapter <port> <name>` + `testkit/spitest` + Podman 集成夹具，将单个适配器的开发与契约验证耗时从 3–5 天压缩至 **< 4 小时**。

---

## 4. 云原生与 CNCF 边界矩阵

遵循 2025–2026 **Kubernetes Gateway API + Istio Ambient Mesh** 无 Sidecar 化趋势，明确“框架必做”与“委托基础设施”边界：

| 关注点 | gGo 负责（`core`/`kit`/`contrib`/`cmd/ggo`） | 委托给 CNCF 基础设施 / 专用引擎 |
|---|---|---|
| 协议与流式 | `core/httpx`（REST + SSE 取消级联）、`contrib/transport/connect`、`contrib/transport/grpc` | 自研网络栈（Netpoll/fasthttp）、Dubbo Hessian2 |
| 中间件代数 | Tower 风格跨传输 `spi.Invoker`/`spi.Middleware`（鉴权/OTel/预算/熔断/限流/幂等写一次） | 边缘 WAF、南北向 TLS 终止与灰度切流（Gateway API / Envoy） |
| 服务治理 | 纯标准库 `kit/client`（`Selector`：`P2C`/`WRR` + 泳道过滤 + 诊断）、W3C `baggage` 透传 | 东西向 L4 mTLS 与复杂 L7 路由（Istio Ambient `ztunnel`/Waypoint） |
| 一致性与异步 | `kit/outbox`（`SKIP LOCKED` + DLQ + `InboxStore`）、`Idempotency-Key`、`spi.Locker`、River/Temporal/Restate 薄集成 | 自研分布式事务 SQL 代理（Seata AT/XA）、自研工作流引擎、自研 ORM |
| 配置与特性 | 多层配置 + `Dynamic[T].OnChange`、`contrib/flags/openfeature`、`contrib/config/k8s` | 密钥 KMS 与轮转控制面（Vault / External Secrets） |
| 观测与开发 | 五信号 OTel/Prom/Slog、`ggo dev`（Podman + Aspire OTLP `:18888`）、OTel Weaver 校验 | 遥测采集存储与告警（OTel Collector / Prometheus / Tempo） |

---

## 5. 宪法修订案 SLOC 天花板（已批准，修订案 A-6 现行口径）

**保持不变**：[constitution.md](sdd/constitution.md) 的 9 条工程铁律 `P1`–`P9` 全部保留，尤其是 **`core/` 零第三方依赖**、**`kit/*` 零跨 `kit` 依赖**、**禁 `init()` 与全局可变状态**、**显式鉴权 Fail-Closed** 与 **删除优先**（`core/httpx/bind.go` 受控偏移计划为 P6 唯一例外）。

**现行 SLOC 天花板（修订案 A-6，替代 A-5 24 模块上限，详见 [constitution.md](sdd/constitution.md)）：**

| 模块 | 历史上限 (`v0.6-rc`) | 现行 SLOC 上限 (`A-6`) | 净增额度 | 主要用途 |
|---|---:|---:|---:|---|
| `core/` | 2,800 | **4,250** | +1,450 | 跨传输契约、生命周期和 HTTP 扩展（`contract`/`spi`/`host`/`httpx`） |
| `kit/` | 2,300 | **6,200** | +3,900 | 客户端治理、配置、Outbox、鉴权、观测、限流熔断与 `kit/openapi` |
| `analyzer/` | 1,100 | **3,050** | +1,950 | `GGO001`–`GGO014` 分布式规则与 `go.work` 工作区分析 |
| `cmd/ggo/` | 1,500 | **3,200** | +1,700 | `ggo add`/`gen adapter`、`$ref` 递归 diff、分层 `llms.txt`、`--workspace`、6 工具 MCP |
| `testkit/` | 350 | **2,050** | +1,700 | `testkit/spitest` 契约 TCK + 多传输测试助手 |
| **五模块合计** | **8,050** | **18,750** | **+10,700** | 各模块额度独立、不能挪用；总模块数已从 31 → 24 收敛至 9 |

---

## 6. 四阶段演进路线图（Stage 0 → Stage 3）

```mermaid
flowchart LR
    S0["Stage 0: v1.0.0<br/>SPI 解耦 + 5 缺陷修复<br/>Tier-1 插槽 + spitest"] --> S1["Stage 1: v1.1-v1.2<br/>ConnectRPC + 生态桥<br/>kit/client + ggo add"]
    S1 --> S2["Stage 2: v1.3-v1.5<br/>Outbox/幂等/分布式锁<br/>GGO010-014 + 多服务 Harness"]
    S2 --> S3["Stage 3: v2.0<br/>ggo dev + 运行时 MCP 闭环<br/>Agentic SSOT + Eval v3"]
```

| 阶段 | 目标版本 | 周期估算 | 核心交付物 | 放行硬门禁（DoD） | 详细设计 |
|---|---|---|---|---|---|
| **Stage 0** | `v1.0.0`（GA 冻结） | 1–2 周 | 传输无关 `Authenticator`、上下文键下沉、`Invoker`/`Middleware`、CloudEvents `Message`/`Delivery`、修复 5 个核心缺陷、`NewFuncComponent`/`NewWorkerTransport`/`Suite`、`httpx` `Mount`/TLS/SSE、`testkit/spitest`、NATS JetStream、多模块 `go.mod` 与 `GOWORK=off` 门禁、3 项 GA 阻塞清零 | 19+ 模块 `scripts/ci_local.sh` + 全模块 `GOWORK=off` 全绿；11 个 `contrib/*` 全过 `spitest`；Linux 隔离宿主基准达标；真实 Nacos+Java 联通验收 | [stage-0-spi-and-pre-v1-fixes.md](sdd/v2/stage-0-spi-and-pre-v1-fixes.md) |
| **Stage 1** | `v1.1–v1.2` | 3–4 周 | `contrib/transport/connect`、`contrib/broker/watermill`、`contrib/broker/kafka`、`contrib/config/koanf`、`contrib/config/k8s`、`contrib/registry/etcd`、`contrib/resilience/sentinel`、`kit/client`（`Selector`/P2C/WRR/泳道/gRPC resolver）、`kit/defaults` (`EnterpriseSuite`)、`kit/config` 多层合并+`OnChange`、`ggo add`/`ggo gen adapter`、Gin/Echo/Chi 迁移样板、`contrib/CATALOG.md` | `ggo gen adapter` 生成适配器 <4h 通过 `spitest`；ConnectRPC 单端口 HTTP+gRPC+gRPC-Web 互通；真实 Podman Nacos+JVM+Sentinel 演练通过；双协议泳道端到端测试通过 | [stage-1-middleware-and-client-governance.md](sdd/v2/stage-1-middleware-and-client-governance.md) |
| **Stage 2** | `v1.3–v1.5` | 4–6 周 | `kit/outbox`（`SKIP LOCKED` + DLQ + `InboxStore`）、`IdempotencyMiddleware`、`spi.Locker`（Fencing Token + 续租）、`contrib/flags/openfeature`、River/Temporal/Restate 官方集成、`ggo delta` 递归 `$ref`+Proto/AsyncAPI、分层 `llms.txt`、`go.work` 工作区 `check`/`map`、`GGO010`–`GGO014`、多传输 `testkit` | 多副本 Outbox 压测零重复投递/零丢消息；`ggo delta` 拦截 `$ref` 破坏性变更；`GGO010`–`GGO014` 全量正反例 `analysistest` 通过；100 路由服务 `ggo docs` 成功且索引 `<4KB` | [stage-2-distributed-data-and-fleet-harness.md](sdd/v2/stage-2-distributed-data-and-fleet-harness.md) |
| **Stage 3** | `v2.0` | 3–5 周 | `ggo dev`（rootless Podman + Aspire OTLP `:18888`）、`kit/obs.TraceBuffer`（loopback 开关）、`ggo_trace_inspect` & `ggo_smoke_call` MCP 工具、`EndpointMeta` → 运行时 `contrib/mcp` + A2A Agent Card、`ggo docs --otel-weaver`、可选 `contrib/ai`、`evals/tasks_v3.json` | 单命令 `ggo dev` 拉起依赖+面板并输出 Trace；MCP 闭环在 Eval v3 实现正 ROI（含 `pass_at_1` 与 `violations_per_task`）；运行时 MCP 100% 继承 `GGO004` 鉴权与限流，零绕过 | [stage-3-ai-native-closed-loop.md](sdd/v2/stage-3-ai-native-closed-loop.md) |

---

## 7. 多 Agent 协同开发与 SDD v2 交付协议

1. **需求溯源**：每次提交与 PR 必须引用 `REQ-V2-S{0..3}-NNN`，跨阶段符号变更必须先更新 [docs/sdd/v2/README.md](sdd/v2/README.md) 中的权威符号注册表。
2. **先红后绿 TDD**：每个任务必须先写复现失败测试并确认失败原因，再做最小实现。
3. **统一验证门禁**：`bash scripts/ci_local.sh` 必须覆盖全部 `go.work` 模块并新增逐模块 `GOWORK=off` 构建/单测核验；涉及热路径改动须在隔离 Linux 环境跑 `benchstat`。
4. **明确不做（Non-Goals）**：
   - 不自研 HTTP/gRPC/MQTT/Kafka/Redis 协议栈或 Netpoll 类事件循环；
   - 不内置运行时反射 DI 容器（如 `fx`/`dig`）或专有业务 DSL（如 `.api`）；
   - 不自研分布式事务 SQL 代理（Seata AT/XA）、工作流引擎或 ORM；
   - 不将 `podman`/`testcontainers` 运行时依赖或 AI SDK 引入 `core/` 或 `kit/`。
