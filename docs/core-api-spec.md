# gGo 核心 API 速查（v0.6）

Multi-Module `go.work`：`core` 仅依赖 Go 1.26+ 标准库；`kit` 仅依赖 `core`+stdlib；第三方中间件隔离在 `contrib/*`。

## 1. Layer 0：`core/`

- **`core/contract`**：`ErrorKind`（`KindUnknown=0`、`KindInvalidArgument`=400、`KindUnauthenticated`=401、`KindForbidden`=403、`KindNotFound`=404、`KindConflict`=409、`KindRateLimited`=429、`KindInternal`=500、`KindUnavailable`=503）；`NewError(kind, code, msg) *Error`（不可变，`Kind()`/`Code()`/`Message()`/`HTTPStatus()`/`Unwrap()`/`WithHint`/`WithCause`/`WithCode`/`WithViolations`）；`ResolveError(err, mapper)`；`ErrorSpec`；`FieldViolation`；`Principal{Subject, Tenant, Roles, Perms}`、`HasPerm(p)`、`ContextWithPrincipal(ctx, p)`、`PrincipalFromContext(ctx) (Principal, bool)`、`ClearPrincipal(ctx)`；`AuthPolicy`（`PolicyUnset`/`PolicyPublic`/`PolicyRequireAuth`/`PolicyRequirePerm`）；`AuthScheme`、`AuthVerifier`（`Verify(ctx, *http.Request) (Principal, error)`）。
- **`core/spi`**：`TxManager`（`WithinTx(ctx, func(context.Context) error) error`）、`Limiter`、`ConfigSource`、`TraceExtractor`（`func(context.Context) (string, string)`）、`ResponseCodec`、`ErrorCodec`。
- **`core/host`**：`host.New(WithLogger, WithTransports, WithHealthRunner)` → `h.Run(ctx)`；`Transport`（`RoleEntry`/`RoleWorker`/`RoleAdmin`，实现 `Name`/`Role`/`Bind`/`Serve`/`Drain`）。
- **`core/httpx`**：
  - 构造：`httpx.New(WithName, WithAddr, WithLogger, WithAuthVerifier, WithAuthScheme, WithMiddleware, WithPostAuthMiddleware, WithErrorMapper, WithErrorCodec, WithResponseCodec, WithMaxBodyBytes, WithTimeout, WithTraceExtractor)` → `s.Group(prefix, mws...)`、`s.Raw(m, p, h, opts...)`、`s.Build()`、`s.ServeHTTP(w, r)`、`s.Endpoints()`、`s.AuthSchemes()`。
  - 泛型路由（Handler 签名 `func(context.Context, Req) (Resp, error)`，空参用 `httpx.Empty`）：`httpx.Get/Post/Put/Patch/Delete[Req, Resp](r, pattern, fn, opts...)`。
  - 端点选项（`GGO004` 必填鉴权）：`httpx.Public()`、`httpx.RequireAuth()`、`httpx.RequirePerm(p)`、`httpx.UseAuthScheme(name)`、`httpx.SuccessStatus(code)`、`httpx.Timeout(d)`、`httpx.Errors(specs...)`。
  - 绑定 Tag（启动期预编译，零 `unsafe` 零热路径反射）：`path:"id"`、`query:"limit" default:"20"`、`header:"..."`、`json:"..."`、`validate:"required,min=1,max=100,oneof=a|b"`。
  - 辅助：`Middleware`（`func(http.Handler) http.Handler`）、`RequestIDFromContext(ctx)`、`TraceIDFromContext(ctx)`、`RoutePattern(ctx)`。
  - 错误响应：`{"error":{"code":"...","message":"...","request_id":"...","trace_id":"..."}}`；成功直接序列化 `Resp` JSON。

## 2. Layer 1：`kit/` & Layer 1.5：`contrib/*`

- **`kit/config`**：`config.Load[T](WithEnvPrefix, WithFile, WithAllowMissingFile, WithSource, WithValidator, WithSecretRoot) (*T, error)`；`config.Redact(v) map[string]any`（`secret:"true"`/`mask:"true"`/`secretfile:"..."` 脱敏为 `"***REDACTED***"`）；`config.Dynamic[T]`、`config.Watch[T]`。
- **`kit/obs`**：`obs.NewLogger(opts...)`、`obs.NewAdminServer(opts...)`。Prometheus 指标与隔离 Registry 在 `contrib/obs/prom`（包名 `promobs`）。
- **`kit/resilience`**：`NewLocalLimiter(WithGlobal(rate, burst), WithKeyLimit(rate, burst), WithMaxKeys, WithShards) (spi.Limiter, error)`；`RateLimit(lim, keyFn) (func(http.Handler) http.Handler, error)`（`keyFn==nil` 全局限流）；`MaxInFlight`、`NewCircuitBreaker`、`Retry`、`OutboundRoundTripper`。
- **`kit/auth`**：`NewAPIKeyVerifier`、`NewRBACPolicy`（OIDC/JWT/JWKS 在 `contrib/auth/oidc`）。
- **`kit/data` & `kit/data/sqltx`**：`data.NewDB(ctx, opts...)`、`data.NewTxManager(data.WithDB(db)) (spi.TxManager, error)`（支持嵌套 Savepoint 与 panic 回滚）；事务内用 `sqltx.Current(txCtx) *sql.Tx` 或 `sqltx.Executor(txCtx, db)`。
- **`kit/jobs`**：`jobs.NewPool(WithQueueSize, WithConcurrency, WithDrainTimeout, WithName, WithOnError, WithRetryBaseDelay) (*Pool, error)`；`Register(type, handler)`、`Enqueue(ctx, Job{Type: ...})`（满队列返回 `jobs.ErrQueueFull`）、`Serve(ctx)`、`Drain(ctx)`。
- **`contrib/obs/prom` (`promobs`)**：`promobs.NewMetrics(promobs.WithGoCollectors(false))`、`m.Registry() *prometheus.Registry`、`m.Handler() http.Handler`、`m.Middleware()`、`m.ObserveRequest(...)`。其他适配器：`contrib/obs/otel`、`contrib/auth/oidc`、`contrib/config/{yaml,nacos}`、`contrib/registry/nacos`、`contrib/transport/grpc`、`contrib/data/pgx`、`contrib/broker/nats`、`contrib/resilience/redis`、`contrib/openapi`。

## 3. Layer 2：`testkit/`、`analyzer/`、`cmd/ggo/`

- **`testkit`**：`ta := testkit.NewApp(t, module.Routes)`（或 `NewAppWithOptions`）；`ta.Post(p).AsUser(sub, perms...).JSON(body).Do()` → `AssertStatus`、`AssertErrorCode`、`AssertJSONPath`、`Decode(&dst)`（裸 JSON）、`DecodeEnvelope(field, &dst)`、`Header()`、`Status()`、`Body()`；`testkit.WithRollbackTx(t, db)`。
- **静态规则与 CLI**：`ggo.json` 严格 JSON，豁免注释 `// ggo:allow <RULE_ID> [reason]`，规则 `GGO001`–`GGO009`。
  - 测试：`cd examples && go test -race ./order`
  - 差异门禁：`cd cmd/ggo && go run . check --mode=diff --format=json --root ../../examples`
  - 全量审计：`cd cmd/ggo && go run . check --mode=audit --format=json --root ../../examples`
  - 路由/依赖图：`cd cmd/ggo && go run . map --root ../../examples`
  - 本地 CI：`bash scripts/ci_local.sh`
