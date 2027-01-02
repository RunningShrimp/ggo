# gGo SDD v2 规格索引与跨阶段契约注册表（Stage 0 → Stage 3）

> [!NOTE] v2.0 9 模块收敛同步说明
> 本注册表记录 SDD v2 原始跨阶段符号规划。自 `v2.0` 工作区收敛起，总模块数已由 31 → 24 精简至 **9 模块**（`core`、`kit` [含下沉的 `kit/openapi`]、`contrib`、`contrib/obs`、`contrib/nacos`、`testkit`、`analyzer`、`cmd/ggo`、`examples`；删除根 `.` 与 `contrib/resilience/sentinel`；移除 `core/spi` 未消费的 `IdempotencyStore`/`FlagEvaluator`/`EvalContext` 与 `ggo dev`；`core/httpx/bind.go` 引入受控启动期校验偏移计划并由 `-race`、`FuzzBindAndValidate` 与 `ci_local.sh` 守卫）。现行 API 以 [core-api-spec.md](../../core-api-spec.md) 与源码为准。

本目录将 [v1.0 → v2.0 战略演进路线图](../../roadmap-v1-to-v2.md) 拆解为 4 份可独立评审、可并行实现、可机械验证的 SDD 设计规格。

---

## 1. 阶段拓扑与需求编号命名空间

```mermaid
flowchart LR
    RM["docs/roadmap-v1-to-v2.md<br/>战略路线图与修订案 A-1"] --> S0["stage-0-spi-and-pre-v1-fixes.md<br/>Stage 0 / v1.0.0 GA 冻结"]
    S0 --> S1["stage-1-middleware-and-client-governance.md<br/>Stage 1 / v1.1-v1.2"]
    S1 --> S2["stage-2-distributed-data-and-fleet-harness.md<br/>Stage 2 / v1.3-v1.5"]
    S2 --> S3["stage-3-ai-native-closed-loop.md<br/>Stage 3 / v2.0"]
```

| 文档 | 目标版本 | 需求编号范围 | 核心主题 |
|---|---|---|---|
| [stage-0-spi-and-pre-v1-fixes.md](stage-0-spi-and-pre-v1-fixes.md) | `v1.0.0` | `REQ-V2-S0-001`–`015` | SPI 跨传输解耦、5 大缺陷修复、Tier-1 万能插槽、`testkit/spitest` TCK、NATS JetStream、多模块 `go.mod` 与 GA 阻塞清零 |
| [stage-1-middleware-and-client-governance.md](stage-1-middleware-and-client-governance.md) | `v1.1–v1.2` | `REQ-V2-S1-001`–`015` | `contrib/transport/connect`、`watermill`/`koanf`/`kafka`/`k8s`/`etcd`/`sentinel`、`kit/client`、`kit/defaults`、`ggo add`/`gen adapter`、真实 Java/Nacos 互通 |
| [stage-2-distributed-data-and-fleet-harness.md](stage-2-distributed-data-and-fleet-harness.md) | `v1.3–v1.5` | `REQ-V2-S2-001`–`015` | `kit/outbox`、`Idempotency-Key`、`spi.Locker`、OpenFeature、River/Temporal/Restate、`ggo delta` `$ref` 修复、分层 `llms.txt`、`go.work` CLI、`GGO010`–`GGO014`、多传输 `testkit` |
| [stage-3-ai-native-closed-loop.md](stage-3-ai-native-closed-loop.md) | `v2.0` | `REQ-V2-S3-001`–`012` | `ggo dev`（Podman + Aspire `:18888`）、`kit/obs.TraceBuffer`、`ggo_trace_inspect`/`ggo_smoke_call`、`contrib/mcp` 运行时工具与 A2A、OTel Weaver、`contrib/ai`、Eval v3 |

---

## 2. 权威跨阶段接口与符号注册表（Canonical Symbol Registry）

**约束**：4 个阶段的设计与后续实现必须**逐字复用**以下包路径、类型名、函数名与 CLI/MCP 名称；如需调整签名，必须先更新本表并核查下游阶段引用。

### 2.1 `core/*` 层（Stage 0 引入/冻结，仅 Go 标准库）

| 包路径 | 符号名称 | 定位 |
|---|---|---|
| `core/contract` | `Credentials` | 传输无关凭证载体（`Scheme`、`Token`、`Metadata`、`RemoteAddr`、`TLS`） |
| `core/contract` | `Authenticator` | 传输无关鉴权端口：`Authenticate(ctx context.Context, creds Credentials) (Principal, error)` |
| `core/contract` | `HTTPAuthAdapter` | 将既有 `AuthVerifier` 适配为 `Authenticator` 的迁移桥 |
| `core/contract` | `AuthenticatorToHTTP` | 将 `Authenticator` 适配为 `httpx` 使用的 `AuthVerifier` |
| `core/contract` | `RequestIDFromContext`, `ContextWithRequestID` | 下沉自 `core/httpx`，消除 `kit/obs`/`kit/jobs` 对 `httpx` 的依赖 |
| `core/contract` | `TraceIDFromContext`, `ContextWithTraceID` | 下沉自 `core/httpx`，跨 HTTP/gRPC/Connect/MQ/Jobs 统一 |
| `core/contract` | `TenantFromContext`, `ContextWithTenant` | 传输无关多租户上下文访问器 |
| `core/spi` | `NewJSONErrorCodec() ErrorCodec` | HTTP 与 kit 共用的默认 JSON 错误编码器 |
| `core/contract` | `ApplyOptions[T any, O ~func(*T) error](dst *T, opts []O, nilMessage string) error`、`CheckedOption[T any](ok bool, message string, set func(*T)) func(*T) error` | Stage 2 复用 host 与各 kit 的校验和短路逻辑 |
| `core/spi` | `CallMeta` | Tower 风格统一调用元数据（`Transport`, `Operation`, `Metadata`, `Principal`, `IdempotencyKey`, `TraceParent`） |
| `core/spi` | `Invoker` | `func(ctx context.Context, meta *CallMeta, req any) (any, error)` |
| `core/spi` | `Middleware` | `func(next Invoker) Invoker` |
| `core/spi` | `Message` | 扩展支持 CloudEvents v1.0 字段（`ID`, `Source`, `Type`, `Subject`, `Time`, `ContentType`, `TraceParent`, `IdempotencyKey`, `Payload`, `Headers`） |
| `core/spi` | `Delivery` | 可确认消息投递接口：`Message() Message`, `Ack(ctx context.Context) error`, `Nack(ctx context.Context, requeue bool) error` |
| `core/spi` | `SubscribeOption` | `WithConsumerGroup`, `WithConcurrency`, `WithPrefetch` |
| `core/spi` | `Locker`, `Lease` | `Acquire(context.Context, string, time.Duration) (Lease, bool, error)`，`Lease` 含 `Token() uint64`, `Renew(ctx context.Context) error`, `Release(ctx context.Context) error` |
| `core/spi` | `IdempotencyStore`, `IdempotencyRecord`, `ErrIdempotencyConflict`, `ErrIdempotencyInFlight` | 请求幂等键存储端口（锁定、哈希冲突判定、结果缓存回放） |
| `core/spi` | `FlagEvaluator`, `EvalContext` | 特性开关最小评估端口 |
| `core/host` | `EndpointAddr.Metadata` | 多协议注册元信息字段（定义于 `core/host/transport.go`，透传至 `spi.Registry`） |
| `core/host` | `NewFuncComponent` | Tier-1 生命周期函数包装器（选项：`WithOnStart`, `WithOnStop`, `WithHealth`） |
| `core/host` | `NewWorkerTransport` | Tier-1 `RoleWorker` 包装器（选项：`WithDrainTimeout`） |
| `core/host` | `Suite`, `WithSuite(Suite)` | 选项组合包（借鉴 CloudWeGo `Suite` 模式） |
| `core/host` | `(*Host).Ready() bool` | 暴露给 `AdminServer` `/readyz` 的摘流闸门状态 |
| `core/httpx` | `WithReadHeaderTimeout`, `WithReadTimeout`, `WithWriteTimeout`, `WithIdleTimeout`, `WithTLSConfig`, `WithListener`, `WithH2C` | 开放 `http.Server` 关键参数（支持 `WriteTimeout=0` 流式/SSE、mTLS、h2c） |
| `core/httpx` | `(*Server).Mount` | 挂载多 Verb `http.Handler` 子路由（ConnectRPC/gqlgen/遗留 Gin）并保持显式鉴权策略 |
| `core/httpx` | `(*Group).UsePostAuth` | 路由组级后置鉴权中间件 |
| `core/httpx` | `WithEndpointMeta`, `WithTags`, `WithSummary`, `MaxBodyBytes` | 端点元数据与按路由体大小限制（Server 级已有 `WithMaxBodyBytes`） |
| `core/httpx` | `SSEEvent`, `WriteSSE` | 标准库 SSE 流式输出助手（响应 `ctx.Done()` 取消级联与 flush 错误） |
| `core/httpx` | `MCPToolMeta`, `EndpointMeta.MCPTool`, `WithExposeMCPTool(name, desc string) EndpointOption`, `(*Server).EndpointInvoker(method, pattern string) (spi.Invoker, bool)` | 声明端点可导出为运行时 MCP Tool（Stage 3 `contrib/mcp` 消费） |

### 2.2 `kit/*` 与 `testkit/*` 层（仅 `core` + 标准库，禁跨 `kit` 依赖）

| 包路径 | 符号名称 | 归属阶段 |
|---|---|---|
| `kit/auth` | `RequireRoleCodec`, `RequirePermCodec` | Stage 0 |
| `kit/resilience` | `RateLimitOption`, `WithErrorCodec`, `RateLimitWithOptions`, `MaxInFlightWithCodec` | Stage 0 |
| `kit/obs` | `WithReadinessGate(func() bool)` | Stage 0 |
| `kit/obs` | `SpanRecord`, `TraceQuery`, `TraceQueryResult`, `TraceBufferOption`, `WithTraceBufferMaxSpans`, `WithTraceBufferMaxBytes`, `WithTraceBufferTTL`, `WithTraceBufferSensitiveKeys`, `TraceBuffer`, `NewTraceBuffer`, `Record`, `Query`, `Handler`, `WithTraceBuffer` | Stage 3（仅 loopback + `GGO_DEV_TRACE_INSPECT=1` 启用） |
| `testkit/spitest` | `TxProbe`（`Insert(ctx context.Context, key string) error`、`Exists(ctx context.Context, key string) (bool, error)`） | Stage 0 事务可见性探针 |
| `testkit/spitest` | `TestConfigSource`, `TestRegistryDiscovery`, `TestTxManager`, `TestLimiter`, `TestBroker`, `TestComponentLifecycle` | Stage 0 |
| `kit/client` | `Selector`, `NewSelector(opts ...SelectorOption)`, `WithDiscovery(spi.Discovery)`, `WithSwimlaneFallback`, `NewGRPCResolverBuilder(opts ...ResolverOption)`, `WithResolverSelector(*Selector)`, `Balancer`（`P2C`, `WRR`）, `Filter`, `ErrNoMatchingInstances`, `OutboundClient`, `ErrCircuitOpen`, `W3CTraceBaggagePropagator`, `GRPCResolverBuilder`, `WithResolverTarget(GRPCResolverTarget)` | Stage 1 |
| `kit/defaults` | `EnterpriseSuite`, `WithReadinessGate()`, `WithHTTP(register func(*httpx.Server), opts ...httpx.Option)` | Stage 1（受零跨 `kit` 约束：仅依赖 `core` 契约插槽，一键装配见可选 `contrib/defaults`） |
| `kit/config` | `LoadLayered[T]`, `WithRoot`, `WithSources`, `OnChangeFunc[T]`, `(*Dynamic[T]).OnChange` | Stage 1 |
| `kit/outbox` | `Store`, `Relay`, `InboxStore` | Stage 2 |
| `kit/outbox` | `DBTX`, `TxExtractor`, `Record`, `ClaimRequest`, `Status`（`StatusPending`、`StatusLeased`、`StatusPublished`、`StatusDeadLetter`） | Stage 2 事务边界与消息租约 |
| `kit/outbox` | `Dialect`（`DialectPostgres`、`DialectSQLite`）、`SQLStore`、`SQLStoreOption`、`NewSQLStore`、`SQLiteSchema() string`、`WithDB`、`WithDialect`、`WithTableName`、`WithInboxTableName`、`WithTxExtractor`、`WithDefaultMaxAttempts` | Stage 2 SQL 实现遵循 `Store` 的 `Enqueue`、`Claim`、`MarkPublished`、`Reschedule` 和 `MarkDeadLetter` 签名 |
| `kit/outbox` | `RelayOption`, `NewRelay`, `Flush`, `Run`, `AsTransport`，选项逐项见 Stage 2 §3.1.2。内存去重使用 `MemoryInbox`, `NewMemoryInbox`, `InboxOption`, `WithMaxEntries`，SQL 清理使用 `(*SQLStore).PurgeExpired(context.Context, time.Time) (int64, error)` | Stage 2 |
| `kit/resilience` | `IdempotencyMiddleware`, `IdempotencyHTTPMiddleware`, `IdempotencyOption`、`WithIdempotencyResponseFactory(func(string) any)`，选项逐项见 Stage 2 §3.2.2。HTTP 调用从 `CallMeta.Metadata[":method"]` 和 `[":path"]` 读取服务端方法和路径 | Stage 2 |
| `examples/recipes/contract` | `WorkflowEnvelope{Tenant string; Subject string; Roles []string; TraceParent, IdempotencyKey string}` | Stage 2 §3.5，业务示例 |
| `testkit` | `RPCClient`, `MemoryBroker`, `RecordedSpan`, `ReplayController` 与 Stage 2 §3.8 列出的构造器和断言，`(*MemoryBroker).SubscribeDelivery` 实现 `spi.DeliverySubscriber` | Stage 2 |

### 2.3 `contrib/*` 扩展模块

| 模块路径 | 归属阶段 | 定位 |
|---|---|---|
| `contrib/broker/nats` | Stage 0 | `WithJetStream(opts ...JetStreamOption) Option`、`WithStream(name string, subjects ...string) JetStreamOption`、`WithMaxDeliver(n int) JetStreamOption`、`(*Broker).Conn`、`(*Broker).JetStream` |
| `contrib/resilience/redis` | Stage 0 | `(*Limiter).Client` |
| `contrib/transport/connect` | Stage 1 | `connecttransport.Adapter.Mount` 使用 `opts ...httpx.EndpointOption` 挂载 Connect/gRPC/gRPC-Web |
| `contrib/broker/watermill` | Stage 1 | `watermillbroker.Broker.Subscribe` / `SubscribeDelivery` 对齐 `spi.Subscriber` / `spi.DeliverySubscriber`。SQL 桥 `NewSQLOutboxBridge(opts ...SQLBridgeOption)` 由 `WithSQLExecutor` 注入 DB 或 Tx |
| `contrib/broker/kafka` | Stage 1 | `kafkabroker.Broker.Subscribe` / `SubscribeDelivery` 对齐 `spi.Subscriber` / `spi.DeliverySubscriber`，实现 `host.Transport` 并提供 `(*Broker).AsWorkerTransport() host.Transport`（纯 Go `twmb/franz-go`） |
| `contrib/config/koanf` | Stage 1 | 万能配置桥（20+ 配置源） |
| `contrib/config/k8s` | Stage 1 | 零 `client-go` 依赖的 ConfigMap/Secret 原子符号链接监听（`OnStart`、`OnStop`、`Health`） |
| `contrib/registry/etcd` | Stage 1 | `etcd/clientv3` 租约注册与 Watch |
| `contrib/resilience/sentinel` | Stage 1 | `alibaba/sentinel-golang` 动态流控适配器 |
| `contrib/transport/grpc/grpctest` | Stage 2 | `NewClient(t testing.TB, register func(grpc.ServiceRegistrar)) *grpc.ClientConn` |
| `contrib/obs/otel` | Stage 3 | `NewTraceBufferProcessor(buf *obs.TraceBuffer) sdktrace.SpanProcessor` |
| `contrib/obs/otel/oteltest` | Stage 2 | `RecordedSpans(rec *tracetest.SpanRecorder) []testkit.RecordedSpan` |
| `contrib/transport/grpc` | Stage 1 | `NewResolverBuilder(*client.GRPCResolverBuilder) resolver.Builder` |
| `contrib/defaults` | Stage 1 | `NewEnterpriseHostSuite(opts ...Option)`（方案 A，`Option`, `WithServiceName`, `WithOIDC`, `WithHTTP`, `WithAdminAddr`, `WithLimiter`, `WithTracing`） |
| `contrib/resilience/redis` | Stage 2 | `NewLocker`, `LockerOption`, `LeaseHandle`, `ErrLockNotAcquired`, `ErrLeaseLost` 和 Stage 2 §3.3.1 的锁选项 |
| `contrib/flags/openfeature` | Stage 2 | `openfeatureflags.New`, `Option`, `Evaluator`, `WithDomain`, `WithProvider`, `WithEvalTimeout`, `WithLogger` |
| `contrib/mcp` | Stage 3 | `runtimemcp` 包的 `Option`, `WithServer`, `WithName`, `WithVersion`, `WithMiddlewares`, `WithAuthExtractor`, `WithAgentCard`, `WithMaxInputBytes`, `WithCallTimeout`, `AgentCardSpec`, `TaskBridge`, `Server`, `NewServer`, `Handler`, `AgentCardHandler`, `RunStdio`（§3.3.2） |
| `contrib/ai` | Stage 3 | `aiobs` 包的 `CostEstimator`, `Usage`（含可选 `Prompt`、`Completion`，JSON 忽略）, `Option`, `WithMeterProvider`, `WithTracerProvider`, `WithCostEstimator`, `WithCapturePrompts`, `WithMaxRetries`, `Instrumentor`, `NewInstrumentor`, `RecordUsage`, `StreamToSSE`（§3.3.4） |

### 2.4 `analyzer/` 与 `cmd/ggo/` 工具链

| 工具 / 模块 | 符号 / 命令名 | 归属阶段 |
|---|---|---|
| `cmd/ggo` | `ggo add`, `ggo gen adapter` | Stage 1 |
| `analyzer` | `GGO010`–`GGO014`（gRPC/Connect/MQ 鉴权、`WithinTx` 内 RPC、非 Outbox 双写、野生 goroutine / `httpx.Context` 泄漏、OTel 高基数属性） | Stage 2 |
| `cmd/ggo/internal/contract` | `DiffAsyncAPI(oldPath, newPath, root string) ([]DeltaFinding, error)`、`DiffProto(oldPath, newPath, root string) ([]DeltaFinding, error)`、`Operation.Tags []string` | Stage 2，超大摘要只写入 `llms-full.txt`，`llms.txt` 始终小于 4096 字节 |
| `cmd/ggo/internal/contract` | `Map(root, filter, snap, snapRoot string, workspace bool) (MapReport, error)`、`ServiceNode`、`TopologyEdge`、`MapReport.Services`、`MapReport.Edges`、`MapReport.Impact` | Stage 2 §3.6.4 |
| `analyzer` | `WorkspaceModule`, `DiscoverWorkspace`, `Violation.Module`, `Options.Workspace bool` | Stage 2 |
| `cmd/ggo/internal/contract` | `Operation.Parameters[].Schema json.RawMessage` 和 Stage 2 §3.6.1 定义的六个 Delta 类型常量 | Stage 2 |
| `cmd/ggo` | `ggo delta --kind openapi\|proto\|asyncapi`, `ggo docs`, `ggo check --workspace`, `ggo map --workspace` | Stage 2 |
| `cmd/ggo` | `ggo dev`, `ggo dev status --format=json`, `ggo dev down`, `ggo docs --otel-weaver`, `--weaver-check` | Stage 3 |
| `cmd/ggo/internal/weaver` | `Registry(raw any, eps []contract.Endpoint) ([]byte, error)`, `Manifest` | Stage 3 §3.3.3 |
| `cmd/ggo/internal/dev` | `Config`, `DashboardSpec`, `DepSpec`, `ServiceSpec`, `Option`, `WithConfigPath`, `WithPodmanBin`, `WithShutdownTimeout`, `WithOutput`, `Runner`, `NewRunner`, `CheckPorts`, `Run`, `Down`, `Status`, `PortConflict{Port, Network, Reason}`, `StatusReport{Project, Containers, Services}` | Stage 3 §3.1.3 |
| `cmd/ggo/mcp` | `ggo_trace_inspect`, `ggo_smoke_call` | Stage 3 |
| `cmd/ggo/internal/contract` | `(*Snapshot).CheckResponse(method, path string, status int, mediaType string, body []byte) error` | Stage 3，运行时调用复用快照的路径、响应与本地 Schema 引用解析 |

---

## 3. 设计文档统一结构规范

每份 `stage-*.md` 均包含以下 7 个章节：
1. 目标版本、需求清单（`REQ-V2-S{N}-*`）与宪法/LOC 预算影响
2. 架构与关键流程 Mermaid 图（含括号/方括号的节点标签加双引号）
3. 详细设计与精确 Go 契约（含 `GGO008` 函数选项、并发取消 `P7`、默认安全 `P8`）
4. 受影响文件清单与向后兼容/迁移策略
5. 失效模式与 Review Focus（至少 5 个边界/并发/安全隐患及对应测试）
6. 任务拆解与验证计划（DoD：`S{N}-T1..Tk`）
7. 明确不做清单（Explicit Non-Goals）
