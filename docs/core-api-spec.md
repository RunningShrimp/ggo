# gGo 核心 API 速查（v1.6 / SDD v2）

31 模块 `go.work`（`v1.x`）：`core` 仅依赖 Go 1.26+ stdlib；`kit` 仅依赖 `core`+stdlib（禁跨 `kit`）；三方与 SDK 在 `contrib/*`。

## `core/`

- `core/contract`：`ErrorKind`（`KindInvalidArgument`=400、`KindUnauthenticated`=401、`KindForbidden`=403、`KindNotFound`=404、`KindConflict`=409、`KindRateLimited`=429、`KindInternal`=500、`KindUnavailable`=503）；`NewError(kind, code, msg)`（`Kind`/`Code`/`Message`/`HTTPStatus`/`Unwrap`/`WithHint`/`WithCause`/`WithViolations`）；`Principal{Subject, Tenant, Roles, Perms}`、`HasPerm`、`PrincipalFromContext`/`ContextWithPrincipal`；`AuthPolicy`、`AuthVerifier`、`Credentials`、`Authenticator`、`HTTPAuthAdapter`、`AuthenticatorToHTTP`；`RequestIDFromContext`/`ContextWithRequestID`、`TraceIDFromContext`/`ContextWithTraceID`、`TenantFromContext`/`ContextWithTenant`；`ApplyOptions`、`CheckedOption`。
- `core/spi`：`TxManager`（`WithinTx`）、`Limiter`、`ConfigSource`、`TraceExtractor`、`NewJSONErrorCodec`；`CallMeta`、`Invoker`、`Middleware`、`Chain`；CloudEvents `Message`、`Delivery`、`DeliverySubscriber`（`WithConsumerGroup`/`WithConcurrency`/`WithPrefetch`）；`Locker`/`Lease`；`IdempotencyStore`/`IdempotencyRecord`/`ErrIdempotencyConflict`/`ErrIdempotencyInFlight`；`FlagEvaluator`/`EvalContext`。
- `core/host`：`host.New(WithLogger, WithTransports, WithHealthRunner, WithSuite)` → `Run(ctx)`、`Ready()`；`Transport`（`RoleEntry`/`RoleWorker`/`RoleAdmin`）；`NewFuncComponent`、`NewWorkerTransport`、`Suite`/`WithSuite`。
- `core/httpx`：`httpx.New(WithName, WithAddr, WithLogger, WithAuthVerifier, WithAuthScheme, WithMiddleware, WithErrorMapper, WithTimeout, WithWriteTimeout(0), WithH2C, WithTLSConfig, WithListener)` → `Group(prefix, mws...)`（含 `UsePostAuth`）、`Raw`、`Mount`、`Build`、`ServeHTTP`、`Endpoints`、`EndpointInvoker`；泛型 `Get/Post/Put/Patch/Delete[Req, Resp]`（`Empty`）；`SSEEvent`/`WriteSSE`。
  - 选项（`GGO004` 必选鉴权）：`Public()`、`RequireAuth()`、`RequirePerm(p)`、`UseAuthScheme`、`SuccessStatus`、`Timeout`、`MaxBodyBytes`、`WithTags`、`WithSummary`、`WithEndpointMeta`、`WithExposeMCPTool(name, desc)`。
  - Tag：`path:"id"`、`query:"limit" default:"20"`、`header`、`json`、`validate:"required,min=1,max=100,oneof=a|b"`（**校验失败自动回 HTTP `422` `VALIDATION_FAILED`**）。`Middleware` = `func(http.Handler) http.Handler`。

## `kit/` & `contrib/*`

- `kit/config`：`Load[T](WithEnvPrefix, WithFile, WithAllowMissingFile, WithSource, WithValidator)`、`LoadLayered[T]`、`Redact`（`secret:"true"`/`mask:"true"`）、`Dynamic[T]`（`OnChange`）、`Watch[T]`。
- `kit/obs`：`NewLogger`、`NewAdminServer(WithReadinessGate, WithTraceBuffer)`、`TraceBuffer`/`NewTraceBuffer`（loopback + `GGO_DEV_TRACE_INSPECT=1`）。Prometheus 在 `contrib/obs/prom`（`promobs.NewMetrics(WithGoCollectors(false))`、`Registry()`、`Handler()`、`Middleware()`）；OTel 在 `contrib/obs/otel`（`WrapRoundTripper`、`NewTraceBufferProcessor`）。
- `kit/resilience`：`NewLocalLimiter(WithGlobal(rate, burst), WithKeyLimit(...)) (spi.Limiter, error)`；`RateLimit(lim, keyFn) (func(http.Handler) http.Handler, error)`（`keyFn==nil` 全局限流；传 `httpx.Group` 须转 `httpx.Middleware(mw)`）；`MaxInFlight`、`NewCircuitBreaker`、`Retry`、`OutboundRoundTripper`、`IdempotencyMiddleware`/`IdempotencyHTTPMiddleware`。
- `kit/client`：`Selector`/`NewSelector`（`P2C`/`WRR`/泳道）、`OutboundClient`、`NewGRPCResolverBuilder`、`W3CTraceBaggagePropagator`。
- `kit/outbox`：`SQLStore`/`NewSQLStore`/`SQLiteSchema`、`Relay`/`NewRelay`（`Flush`/`Run`/`AsTransport`）、`MemoryInbox`/`NewMemoryInbox`。
- `kit/defaults`：`EnterpriseSuite`（仅依赖 `core`；一键装配在 `contrib/defaults`）。
- `kit/auth`：`NewAPIKeyVerifier`、`NewRBACPolicy`、`RequireRoleCodec`/`RequirePermCodec`（OIDC 在 `contrib/auth/oidc`）。
- `kit/data` & `kit/data/sqltx`：`NewTxManager(data.WithDB(db)) (spi.TxManager, error)`（Savepoint+panic 回滚）；事务内 `sqltx.Current(txCtx) *sql.Tx`。
- `kit/jobs`：`NewPool(WithQueueSize, WithConcurrency, WithDrainTimeout) (*Pool, error)`；`Register`、`Enqueue`（满回 `ErrQueueFull`）、`Serve`、`Drain`。
- `contrib/mcp`（`runtimemcp`）：`NewServer(WithServer, WithAuthExtractor, WithMiddlewares)` 经 `EndpointInvoker`+`spi.Invoker` 暴露 `WithExposeMCPTool` 端点，与 HTTP 共享 `GGO004` 鉴权；禁信任参数里的 `role`/`tenant_id`。

## `testkit`、`analyzer`、`cmd/ggo`

- `testkit`：`NewApp(t, mod.Routes)` → `Get/Post(p).AsUser(sub, perms...).JSON(body).Do()` → `AssertStatus`/`AssertErrorCode`/`AssertJSONPath`/`Decode`/`Header`/`Status`；`WithRollbackTx`；契约套在 `testkit/spitest`。
- `GGO001`–`014`（`// ggo:allow GGO00X [reason]`）：`001`–`004` 边界/错误单处处理/禁 `init`/HTTP 鉴权；`005` 传 `ctx`（禁 `context.Background()` 截断）；`006`–`007` 出站超时/低基数；`008` **仅限返回 `error` 的导出 `New*`（可选 `ctx` + `opts ...Option`）**；`009` `core/` 禁 `unsafe`/未缓存反射；`010`–`014` RPC/MQ 鉴权、禁事务内网络调用、强制 Outbox、受监管 goroutine、禁 OTel 高基数属性。
- 命令：`cd examples && go test -race ./order && cd ../cmd/ggo && go run . check --mode=audit --format=json --root ../../examples`（另有 `--workspace`、`--mode=diff`、`map`、`add`、`dev`）。
