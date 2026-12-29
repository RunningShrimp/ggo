# 详细设计 02：`kit/*` 企业级标准件设计

> **历史文档说明**：本文档反映 pre-v0.5 时期的设计，当前 24 模块 `kit/*` 与 `contrib/*` API 请以 [docs/architecture.md](../architecture.md) 与 [docs/core-api-spec.md](../core-api-spec.md) 为准。

- 状态：Detailed Design v1.0 (pre-v0.5 历史参考)
- 所属层级：Layer 1（各子包独立解耦，仅依赖 `core/` 与少量成熟稳定的底层标准库/协议 SDK）
- 设计铁律：有界资源（Limit Everything）、安全默认（Secure by Default）、12-Factor 兼容、构造期 Fail-Fast

---

## 1. `kit/config`：强类型分层配置与脱敏引擎

### 1.1 加载优先级（从低到高覆盖）
1. 结构体字段 `default:"..."` 声明的编译期安全默认值
2. 基础配置文件（`config.yaml` / `config.json`）
3. 环境差异文件（`config.<env>.yaml`，路径读取受 `os.Root` 约束防目录穿越）
4. 环境变量覆盖（如前缀 `APP_` + 嵌套下划线映射 `APP_DB_MAX_OPEN_CONNS`）
5. 外部 Secret 文件挂载（如 K8s Secret 卷 `/var/run/secrets/...`）

### 1.2 核心接口与脱敏规范

```go
package config

type Option func(*loader) error

func WithFile(path string) Option
func WithEnvPrefix(prefix string) Option
func WithAllowMissingFile() Option

// Load 加载、合并、校验并返回强类型配置指针；任意必填项缺失或范围越界直接返回错误。
func Load[T any](opts ...Option) (*T, error)

// Redact 返回安全可日志打印的配置快照，所有标记 `secret:"true"` 或 `mask:"true"` 的字段替换为 "***REDACTED***"。
func Redact[T any](cfg *T) map[string]any
```

设计约束：
- 强制复用 `core` 校验标签规则（如 `validate:"required,gte=1,lte=500"`），启动期一次性报告全部配置错误，拒绝在运行期踩雷。
- 禁止包级全局配置单例（如 `config.GetString(...)`），所有模块必须通过构造函数显式接收自己所需的子配置结构体（Interface Segregation for Config）。

---

## 2. `kit/obs`：五信号一体化可观测引擎

遵循 `Logs + Metrics + Traces + Profiles + Health` 协同联动原则。

### 2.1 结构化日志（`log/slog`）
- **生产默认 JSON 输出至 `stdout`**；开发环境支持可读文本格式切换。
- **Trace 自动关联**：封装 `traceSlogHandler`（包装 `slog.Handler`，Go 1.26+ 多路输出优先复用 `slog.NewMultiHandler`），从 `ctx` 自动提取 `trace_id`、`span_id`、`request_id` 写入属性，业务代码只需调用 `slog.InfoContext(ctx, "order created", slog.String("order_id", id))`。
- **脱敏属性过滤器**：在 `ReplaceAttr` 钩子中拦截敏感键名（`password`、`token`、`authorization`、`secret`、`credit_card`、`id_card`），杜绝 PII 与密钥误打入日志。
- **零装箱热路径日志**：请求访问日志中间件统一使用 `slog.LogAttrs` 记录固定低基数消息 `"http_request"` 及结构化字段（`method`、`route`、`status`、`duration_ms`、`bytes`、`request_id`）。

### 2.2 指标体系（Prometheus / OpenTelemetry）
所有内置指标强制遵循低基数原则，**绝不将原始 URL Path、UserID、OrderID 写入 Label**：

| 指标名 | 类型 | 标签（严格有界） | 用途 |
| :--- | :--- | :--- | :--- |
| `ggo_http_requests_total` | `Counter` | `method`, `route`, `status_class` (`2xx`/`4xx`/`5xx`) | 流量与错误率（RED） |
| `ggo_http_request_duration_seconds` | `Histogram` | `method`, `route` | 聚合 P50/P90/P99 分位数，支持挂载 `trace_id` Exemplar |
| `ggo_http_inflight_requests` | `Gauge` | `route` | 饱和度与并发水位监控 |
| `ggo_module_health_status` | `Gauge` | `module` | 各模块就绪健康状态（`1`/`0`） |

### 2.3 分布式追踪与独立管理面（Admin Server）
- **Tracing**：接入 OpenTelemetry `TracerProvider`，自动从请求头解析 W3C `traceparent`/`tracestate`，为每个匹配路由创建 Span（名称统一为 `"HTTP METHOD /route/pattern"`），错误自动标记 `codes.Error` 并调用 `span.RecordError(err)`。
- **独立管理端口（推荐默认 `:9091`，仅绑定内网回环/Pod IP）**：
  - `/healthz`：存活探针（轻量无外部依赖）
  - `/readyz`：就绪探针（并发调用所有 `HealthChecker`，单探针强制超时上限 `2s`）
  - `/metrics`：Prometheus 抓取端点
  - `/debug/pprof/*`：**默认关闭**，仅当环境变量 `GGO_PPROF_ENABLED=true` 时动态挂载至管理端口，绝不暴露于公网业务端口。

---

## 3. `kit/resilience`：稳定性与过载保护中间件

### 3.1 限流与并发负载卸载
- **`MaxInFlight(limit int)`**：基于非阻塞有界信号量（`chan struct{}` 或原子计数器）；超过并发上限瞬间返回 `429 Too Many Requests`（`Retry-After` 头），保护进程内存与下游数据库连接池不被排队拖死。
- **`RateLimit(cfg)`**：支持全局、按路由模板或按租户/IP 令牌桶限流；按 Key 限流时强制使用**有界 LRU 桶表**（默认上限 `100,000` 个活跃 Key），防止攻击者伪造海量 IP 导致内存 OOM。

### 3.2 三态熔断器（Circuit Breaker）
用于保护对外 HTTP / RPC / 非关键缓存调用：

```text
          失败率/连续失败 >= 阈值
[Closed] ─────────────────────────▶ [Open] (快速失败返回 ErrCircuitOpen)
   ▲                                   │
   │ 探测成功 >= N                      │ 冷却时间 (OpenTimeout) 到期
   │                                   ▼
   └───────────────────────────── [Half-Open] (仅放行有限探测请求)
                                       │
                                       └─ 探测失败 ──▶ 立即回到 [Open]
```

### 3.3 全链路 Deadline 预算与安全重试
- **Deadline 预算传递**：请求入口若已有上游剩余超时，仅在端点配置超时更短时收紧 Deadline，绝不延长已快过期的上下文；向下游发起外呼时可配置预留边际（如预留 `50ms` 给自身错误响应序列化）。
- **Context 感知重试工具 `Retry(ctx, cfg, fn)`**：
  - 仅对明确可重试错误（`IsRetryable`）与幂等操作生效；
  - 指数退避 + Full Jitter（防止惊群）；
  - 每次等待必须使用 `select { case <-ctx.Done(): return ctx.Err(); case <-timer.C: }`，确保取消信号毫秒级生效且及时 `timer.Stop()` 防泄漏。

---

## 4. `kit/auth`：显式策略鉴权与身份验证

### 4.1 与 `core` 的解耦接口

```go
package core

type Principal struct {
	Subject string
	Tenant  string
	Roles   []string
	Perms   map[string]struct{}
	Claims  map[string]any
}

type AuthVerifier interface {
	Verify(ctx context.Context, r *http.Request) (Principal, error)
}
```

### 4.2 内置企业级认证适配器
- **JWT / OIDC Verifier**：
  - 强制显式白名单算法（如仅允许 `RS256`/`ES256`/`EdDSA`，严禁 `alg: none` 与对称/非对称混淆漏洞）；
  - JWKS 公钥集本地缓存 + `golang.org/x/sync/singleflight` 防缓存过期瞬间击穿认证中心；
  - 强制校验 `exp`、`nbf`、`iss`、`aud` 与允许时钟偏移上限。
- **API Key Verifier**：
  - 密钥哈希比较**强制使用 `crypto/subtle.ConstantTimeCompare`** 抵御计时攻击；
  - 支持 Key 前缀索引 + 哈希校验，支持无中断双 Key 轮换。
- **Policy 校验顺序**：
  - `Public()`：跳过 `Verify`（可选解析身份但不阻断）；
  - `RequireAuth()`：`Verify` 失败返回 `401 Unauthenticated`；
  - `RequirePerm(perms...)`：`Verify` 通过后再执行权限集合匹配，缺失任一权限返回 `403 Forbidden` 并记录审计日志（含 `subject`、`route`、`missing_perm`）。

---

## 5. `kit/data`：ORM 中立的数据访问与透明事务

### 5.1 透明事务管理器（`TxManager`）

解决 Go 业务代码中“Service 需要跨 3 个 Repository 保证原子性，又不想把 `*sql.Tx` 或 `*gorm.DB` 泄漏进领域接口”的经典难题：

```go
package data

type TxManager interface {
	// WithinTx 在事务边界内执行 fn：
	// - 若 fn 返回 nil 则提交；
	// - 若 fn 返回 error 或发生 panic，则自动回滚（panic 回滚后继续上抛给 Recover 边界）；
	// - 同池嵌套默认复用或显式开启 Savepoint，跨池嵌套在回调前报错。
	WithinTx(ctx context.Context, fn func(ctx context.Context) error, opts ...TxOption) error
}
```

内部传递机制：
- `kit/data/sqltx` 使用未导出类型 `type sqlTxKey struct{}` 将 `*sql.Tx` 注入 `ctx`；
- Repository 层通过 `exec := sqltx.Executor(ctx, r.db)` 一行获取当前执行器（同池返回 `*sql.Tx`，其他池直接使用传入的 `*sql.DB`，其写入独立提交），无缝兼容原生 `database/sql`、`pgx` 与 `sqlc` 生成代码。
- 同理提供 `kit/data/gormtx` 适配器，使 GORM 用户享受完全一致的领域层零侵入体验。

### 5.2 连接池有界强制校验
`kit/data` 的 DB 初始化构造器强制校验以下参数非零且合理，否则在 `NewDB()` 时报错：
- `MaxOpenConns`（防打满数据库最大连接数）
- `MaxIdleConns`（`<= MaxOpenConns`）
- `ConnMaxLifetime` 与 `ConnMaxIdleTime`（防云上 LB / NAT 静默断连导致僵尸连接报错）
- 自动注册 `core.HealthChecker`（带 `PingContext` 超时控制）与 `core.Stopper`（优雅关闭连接池）。

---

## 6. `kit/jobs`：有界异步任务与定时调度

```go
package jobs

type Job struct {
	Type           string
	Payload        []byte
	IdempotencyKey string        // 可选幂等键，防止重复投递造成重复扣款/发信
	Timeout        time.Duration // 必填或由队列默认提供上限
	MaxRetries     int
}

type Enqueuer interface {
	Enqueue(ctx context.Context, job Job) error
}

type WorkerModule interface {
	core.Module
	core.Starter
	core.Stopper
	Register(jobType string, handler func(ctx context.Context, payload []byte) error)
}
```

工程保障：
- **有界 Worker Pool**：固定 `Concurrency` 与有界队列深度；队列满时采用显式背压或返回 `ErrQueueFull`，绝不无限制 `go func()` 派生孤儿 Goroutine。
- **请求后异步工作上下文规范**：当 HTTP Handler 需要触发非阻塞任务投递或审计写入时，若需脱离 HTTP 取消信号，通过辅助函数 `jobs.DetachContext(ctx, 5*time.Second)`（内部基于 `context.WithoutCancel(ctx)` + `context.WithTimeout`）保留 `trace_id` 同时确保有界退出。
- **优雅停机**：`OnStop(ctx)` 立即停止拉取新任务，等待在途任务执行完毕或直至 `ctx` 超时，未完成任务安全释放租约或退回队列。
