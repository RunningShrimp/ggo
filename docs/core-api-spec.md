# gGo 核心 API 速查（v0.6）

Multi-Module `go.work`：`core` 仅依赖 Go 1.26+ stdlib；`kit` 仅依赖 `core`+stdlib；三方中间件在 `contrib/*`。

## Layer 0：`core/`

- `core/contract`：`ErrorKind`（`KindInvalidArgument`=400、`KindUnauthenticated`=401、`KindForbidden`=403、`KindNotFound`=404、`KindConflict`=409、`KindRateLimited`=429、`KindInternal`=500、`KindUnavailable`=503）；`NewError(kind, code, msg) *Error`（`Kind()`/`Code()`/`Message()`/`HTTPStatus()`/`Unwrap()`/`WithHint`/`WithCause`/`WithViolations`）；`Principal{Subject, Tenant, Roles, Perms}`、`HasPerm`、`PrincipalFromContext(ctx)`、`ContextWithPrincipal`；`AuthPolicy`、`AuthVerifier`。
- `core/spi`：`TxManager`（`WithinTx(ctx, func(context.Context) error) error`）、`Limiter`、`ConfigSource`、`TraceExtractor`。
- `core/host`：`host.New(WithLogger, WithTransports, WithHealthRunner)` → `Run(ctx)`；`Transport`（`RoleEntry`/`RoleWorker`/`RoleAdmin`）。
- `core/httpx`：
  - `httpx.New(WithName, WithAddr, WithLogger, WithAuthVerifier, WithAuthScheme, WithMiddleware, WithErrorMapper, WithTimeout)` → `Group(prefix, mws...)`、`Raw(m, p, h, opts...)`、`Build()`、`ServeHTTP`、`Endpoints()`。
  - 泛型路由（`func(context.Context, Req) (Resp, error)`，空参 `httpx.Empty`）：`httpx.Get/Post/Put/Patch/Delete[Req, Resp](r, p, fn, opts...)`。
  - 鉴权选项（`GGO004` 必填）：`Public()`、`RequireAuth()`、`RequirePerm(p)`、`UseAuthScheme(n)`、`SuccessStatus(code)`、`Timeout(d)`。
  - 绑定/校验 Tag（启动期预编译）：`path:"id"`、`query:"limit" default:"20"`、`header:"..."`、`json:"..."`、`validate:"required,min=1,max=100,oneof=a|b"`。**`validate:` 标签失败由框架自动返回 HTTP `422`（`VALIDATION_FAILED`）。**
  - `Middleware` = `func(http.Handler) http.Handler`；`RequestIDFromContext(ctx)`、`TraceIDFromContext(ctx)`。

## Layer 1：`kit/` & `contrib/*`

- `kit/config`：`Load[T](WithEnvPrefix, WithFile, WithAllowMissingFile, WithSource, WithValidator) (*T, error)`；`Redact(v)`（`secret:"true"`/`mask:"true"` 输出 `"***REDACTED***"`）；`Dynamic[T]`、`Watch[T]`。
- `kit/obs`：`NewLogger`、`NewAdminServer`。Prometheus 在 **`contrib/obs/prom`（`promobs`）**：`NewMetrics(WithGoCollectors(false))`、`Registry() *prometheus.Registry`、`Handler() http.Handler`、`Middleware()`。
- `kit/resilience`：`NewLocalLimiter(WithGlobal(rate, burst), WithKeyLimit(...)) (spi.Limiter, error)`；`RateLimit(lim, keyFn)`（`keyFn==nil` 全局限流）；`MaxInFlight`、`NewCircuitBreaker`、`Retry`、`OutboundRoundTripper`。
- `kit/auth`：`NewAPIKeyVerifier`、`NewRBACPolicy`（OIDC/JWT 在 `contrib/auth/oidc`）。
- `kit/data` & `kit/data/sqltx`：`NewTxManager(data.WithDB(db)) (spi.TxManager, error)`（Savepoint+panic 回滚）；事务内用 `sqltx.Current(txCtx) *sql.Tx`。
- `kit/jobs`：`NewPool(WithQueueSize, WithConcurrency, WithDrainTimeout) (*Pool, error)`；`Register`、`Enqueue(ctx, Job{Type: ...})`（满返回 `ErrQueueFull`）、`Serve(ctx)`、`Drain(ctx)`。

## Layer 2：`testkit`、`analyzer`、`cmd/ggo`

- `testkit`：`ta := testkit.NewApp(t, mod.Routes)` → `ta.Get/Post(p).AsUser(sub, perms...).JSON(body).Do()` → `AssertStatus`/`AssertErrorCode`/`AssertJSONPath`/`Decode(&dst)`/`Header()`/`Status()`；`WithRollbackTx(t, db)`。
- 规则 `GGO001`–`GGO009`（`ggo.json`，豁免 `// ggo:allow GGO00X [reason]`）。**`GGO008` 仅限返回 `error` 的导出 `New*` 构造器（须为可选 `ctx` + `opts ...Option`）；不返回 `error` 的构造器不受限，勿擅改既有签名。**
- 命令：`cd examples && go test -race ./order && cd ../cmd/ggo && go run . check --mode=audit --format=json --root ../../examples`（单次串联验证；差异门禁 `--mode=diff`，路由图 `go run . map --root ../../examples`）。
