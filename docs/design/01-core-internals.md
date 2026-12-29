# 详细设计 01：`core` 微内核内部架构与执行机制

> **历史文档说明**：本文档反映 pre-v0.5 单模块时期的内部设计，当前 24 模块 `core/{contract,spi,host,httpx}` 架构与 API 请以 [docs/architecture.md](../architecture.md) 与 [docs/core-api-spec.md](../core-api-spec.md) 为准。

- 状态：Detailed Design v1.0 (pre-v0.5 历史参考)
- 所属层级：Layer 0（零第三方依赖，仅依赖 Go 1.24+ 标准库）
- 对应上游规范：`docs/architecture.md`、`docs/core-api-spec.md`

---

## 1. 模块文件组织

`core/` 保持小而精的包内物理边界，单个文件控制在 300 行以内，职责正交：

```text
core/
├── app.go             # App 构造、Option 校验、Module DAG 启动与优雅停机状态机
├── router.go          # Router 分组、泛型端点注册、ServeMux 装配、冲突检测
├── context.go         # Context 封装、sync.Pool 生命周期管理、私有 Context Key
├── binder.go          # 启动期 bindPlan 编译引擎（path/query/header/json/default）
├── validator.go       # 启动期 validatePlan 编译与内置校验器、自定义 Validator 扩展点
├── schema.go          # 基于 reflect.Type 的 OpenAPI 3.1 JSON Schema 静态推导
├── error.go           # core.Error 模型、ErrorKind 映射表、脱敏编码器与单次日志收口
├── middleware.go      # 标准 Middleware 链式组合、内置 Recover / RequestID / MaxBody
├── health.go          # /healthz 与 /readyz 原子状态机与 HealthChecker 并发聚合
└── *_test.go          # 单元测试、并发竞态测试、Fuzz 测试与 Benchmark 基准
```

---

## 2. 单次 HTTP 请求执行流水线

每个注册的泛型端点 `Get[Req, Resp]` / `Post[Req, Resp]` 在启动期编译为一个标准的 `http.HandlerFunc` 闭包，并挂载到 Go 1.22+ `http.ServeMux`（模式 `"METHOD /path/{param}"`）。

```text
HTTP Request
   │
   ▼
[1. Global Middleware Chain]  (洋葱模型：Recover -> RequestID -> MaxBody -> Obs/Resilience)
   │
   ▼
[2. http.ServeMux Dispatch]   (Go 1.22+ 原生 Method + PathValue 匹配；未命中走统一 404/405 编码)
   │
   ▼
[3. Group Middleware Chain]   (仅当前 Router Group 声明的局部中间件)
   │
   ▼
[4. Endpoint Auth Gate]       (按 EndpointMeta.AuthPolicy 校验 Public / RequireAuth / RequirePerm)
   │  └─ 失败 -> 直接写入 401/403 结构化 core.Error 并终止
   ▼
[5. Context Pool Acquire]     (从 sync.Pool 获取 *core.Context，绑定 r/w/principal/requestID)
   │  └─ defer releaseContext(c)（清空全部引用字段，防内存泄漏与脏读）
   ▼
[6. Endpoint Timeout Derive]  (若 EndpointMeta.Timeout > 0，派生子 ctx 且 defer cancel())
   │
   ▼
[7. bindPlan.Bind(r, &req)]   (按预编译步骤依次写入 path -> query -> header -> default -> json)
   │  └─ 失败 -> 汇总为 KindInvalidArgument + []FieldViolation
   ▼
[8. validatePlan.Check(&req)] (执行预编译字段校验规则 + 可选 req.Validate() 自定义方法)
   │  └─ 失败 -> 汇总全部字段错误（非首错即停），返回 400
   ▼
[9. Typed Handler(c, &req)]   (执行纯业务逻辑，返回 (*Resp, error))
   │
   ▼
[10. Unified Outcome Encoder]
   ├─ err != nil -> ErrorMapper 映射 -> 按级别单次记录 slog.ErrorContext -> 写入标准 JSON 错误
   └─ err == nil -> StatusCode（默认 200；Empty 为 204）-> 编码 *Resp 至缓冲池 -> 写出响应
```

### 关键不变量
- **错误单次记录**：`Handler` 与下游 `Service` 只负责 `fmt.Errorf("...: %w", err)` 向上传递；仅在步骤 `[10]` 按 `ErrorKind` 决定日志级别（`5xx` 记录 `Error` 并带完整内部 `Cause` 链；`4xx` 记录 `Info/Debug` 不触发错误告警）。
- **防止部分写响应污染**：步骤 `[10]` 先将 `*Resp` 序列化到池化 `bytes.Buffer`（受最大缓存上限保护），序列化成功后才调用 `w.WriteHeader` 与 `w.Write`，避免编码中途失败写出半截 JSON 且状态码已锁定为 200。

---

## 3. 启动期预编译绑定与校验引擎（`bindPlan` & `validatePlan`）

为兼顾 FastAPI 式开发体验与 Go 热路径高性能，所有结构反射严格收敛在 `NewApp()` / `Routes()` 阶段。

### 3.1 内部数据结构

```go
type fieldSource uint8

const (
	sourceUnknown fieldSource = iota
	sourcePath
	sourceQuery
	sourceHeader
	sourceJSON
)

// fieldBinder 表示单个非 JSON 字段（path/query/header）的预编译写入步骤。
type fieldBinder struct {
	name       string          // Tag 键名，如 "id" / "page" / "X-User-ID"
	jsonField  string          // 报错时展示给客户端的逻辑字段名
	source     fieldSource
	defaultVal string
	hasDefault bool
	required   bool
	// offset 指向该字段在 Req 结构体中的字节偏移，或通过嵌套 index 路径定位。
	// assignFn 在启动期按字段真实 Go 类型（string/int64/uint64/bool/float64/[]string/TextUnmarshaler）
	// 绑定为专用无反射闭包，热路径仅做 strconv + 指针写入。
	assignFn   func(structPtr unsafe.Pointer, raw string) error
	multiFn    func(structPtr unsafe.Pointer, raws []string) error
}

type bindPlan struct {
	reqType       reflect.Type
	isEmpty       bool          // Req == core.Empty 时直接跳过全部分析与解析
	hasJSONBody   bool          // 是否包含带 json 标签的字段
	disallowExtra bool          // 默认 true：json.Decoder.DisallowUnknownFields()
	steps         []fieldBinder // 仅包含 path / query / header 字段
	validators    []fieldCheck  // 预编译校验闭包列表（含已编译 *regexp.Regexp）
	hasCustomVal  bool          // Req 是否实现 interface{ Validate() error }
}
```

### 3.2 启动期校验与 Fail-Fast 规则
在 `compileBindPlan[Req]()` 阶段立即检测并拒绝以下非法定义（返回 `error` 阻止 `NewApp` 启动）：
1. `Req` 非结构体类型（除 `core.Empty` 外）。
2. `path:"foo"` 引用的参数名 `{foo}` 未在路由模式 `pattern` 中出现。
3. `validate:"..."` 中存在拼写错误的规则名或无法编译的正则表达式。
4. 存在不支持自动转换的 `path`/`query`/`header` 字段类型（未实现 `encoding.TextUnmarshaler` 的复杂结构体）。
5. 同一字段同时标注冲突来源（如同时标注 `path` 与 `json`）。

### 3.3 首批内置校验规则（零外部依赖实现）

| 规则 | 适用类型 | 语义 |
| :--- | :--- | :--- |
| `required` | 全类型 | 非零值（指针非 nil、字符串非空、切片长度 > 0） |
| `min=N` / `max=N` | `string`（按 UTF-8 rune 长度）、数值、切片 | 闭区间下界 / 上界 |
| `gt=N` / `gte=N` / `lt=N` / `lte=N` | 数值类型 | 严格/非严格比较 |
| `oneof=a b c` | `string` / 整数 | 枚举白名单匹配（启动期转为 `map[string]struct{}`） |
| `uuid` / `email` / `url` | `string` | 预编译确定性格式校验（无回溯 ReDoS 风险） |
| `dive` | 切片 / 嵌套结构体 | 递归编译子元素校验计划，报错路径自动拼接如 `items[2].sku` |

复杂跨字段业务逻辑通过实现可选接口 `type Validatable interface { Validate() error }` 或 `ValidateWithContext(ctx context.Context) error` 表达，避免 Tag 语法演变成难读的微型编程语言。

---

## 4. `Router`、分组与冲突检测

### 4.1 不可变分组克隆
调用 `sub := r.Group("/v1/orders", mw1, mw2)` 时：
- 拷贝父级前缀与中间件切片副本（`slices.Clone`），绝不共享底层切片数组，防止后续向 `sub` 追加中间件意外篡改父路由或其他兄弟分组。
- 路由模式标准化：自动拼接规范路径（消除双斜杠 `//`、保留末尾显式斜杠语义），并与 HTTP Method 组合成 Go 1.22+ `ServeMux` 模式 `"POST /v1/orders/{id}"`。

### 4.2 重复路由与策略强制检查
- 所有注册的端点在 `App` 构造期进入统一 `routeRegistry` 切片，保留完整 `EndpointMeta`（Method、Pattern、Summary、AuthPolicy、ReqSchema、RespSchema、DeclaredErrors、SourceFile:Line）。
- 严格模式（默认开启 `WithStrictAuth(true)`）下，若任意端点未显式调用 `Public()`、`RequireAuth()` 或 `RequirePerm(...)`，`NewApp` 直接返回带源文件路径与行号的构造错误。
- `ServeMux.Handle` 若触发模式冲突 panic，由 `Router.build()` 在构建期捕获并转化为可读的 `error` 返回（包含冲突双方端点与注册位置）。

---

## 5. `App` 生命周期状态机与优雅停机

```text
 [Created] ──NewApp()──▶ [Initialized] ──Run()──▶ [Starting Modules (0..N-1)]
                                                       │          │
                                               (任一失败)          (全部成功)
                                                       │          │
                                                       ▼          ▼
                                          [Rollback Stop]      [Serving] (/readyz = 200)
                                          (逆序关闭已启动)          │
                                                                  │ (SIGINT / SIGTERM / ctx.Done)
                                                                  ▼
                                                        [Draining] (/readyz = 503)
                                                                  │ (http.Server.Shutdown)
                                                                  ▼
                                                        [Stopping Modules (N-1..0)]
                                                                  │
                                                                  ▼
                                                             [Stopped]
```

### 优雅停机超时分配策略
假设用户配置 `ShutdownTimeout = 30s`（默认）：
1. 收到退出信号瞬间，将原子标志 `ready.Store(false)`，使 Kubernetes/LB 探针 `/readyz` 立即返回 `503 Service Unavailable`。
2. 若配置了 `DrainDelay`（默认 `0`，生产 K8s 环境建议配置 `3s–5s` 覆盖 kube-proxy 规则同步窗口），先等待摘流缓冲，期间仍正常处理已到达请求。
3. 使用剩余预算的 60%（或显式 `HTTPShutdownTimeout`）执行 `http.Server.Shutdown(httpCtx)` 排空在途连接。
4. 使用剩余预算按模块注册的**严格逆序**调用每个实现 `Stopper` 的模块 `OnStop(stopCtx)`，确保先停上层消费者/任务调度，再关缓存与数据库连接池。
5. 所有 `OnStop` 错误通过 `errors.Join` 聚合返回，绝不因前一个模块关闭失败而跳过后续模块资源释放。

---

## 6. `Context` 与 `sync.Pool` 内存安全

### 6.1 池化清空协议
```go
func (c *Context) reset() {
	c.ctx = nil
	c.req = nil
	c.w = nil
	c.requestID = ""
	c.traceID = ""
	c.principal = Principal{}
	c.hasPrincipal = false
}
```
- 响应缓冲 `bytes.Buffer` 池化时执行上限保护：若某次响应超过 `64KB`（`maxPooledBufferSize`），直接丢弃不归还 `sync.Pool`，防止偶发大响应永久拉高常驻堆内存（经典 Go 缓冲池内存驻留陷阱）。
- 强制文档与 `analyzer` 约定：**严禁将 `*core.Context` 传入异步 Goroutine**；如需在后台延续工作，必须调用 `bgCtx := context.WithoutCancel(c.Context())` 并附加显式 `context.WithTimeout` 传入。

### 6.2 私有 Context Key 规范
所有写入 `context.Context` 的元数据键均采用未导出空结构体类型：
```go
type ctxKeyRequestID struct{}
type ctxKeyPrincipal struct{}
```
杜绝字符串 Key 冲突，且仅用于跨边界请求元数据（RequestID、Trace、Principal、Tx 句柄），严禁用于传递业务函数参数。

---

## 7. `core.Error` 映射与边界脱敏

| `ErrorKind` | HTTP Status | 默认外部 `code` | 日志级别 | 是否暴露内部 `Cause` |
| :--- | :--- | :--- | :--- | :--- |
| `KindInvalidArgument` | `400` | `INVALID_ARGUMENT` | `Info` / `Debug` | 否 |
| `KindUnauthenticated` | `401` | `UNAUTHENTICATED` | `Info` | 否 |
| `KindForbidden` | `403` | `FORBIDDEN` | `Warn` | 否 |
| `KindNotFound` | `404` | `NOT_FOUND` | `Info` / `Debug` | 否 |
| `KindConflict` | `409` | `CONFLICT` | `Info` | 否 |
| `KindRateLimited` | `429` | `RATE_LIMITED` | `Warn` | 否 |
| `KindInternal` | `500` | `INTERNAL_ERROR` | `Error` | **绝不暴露**（对外固定安全文案，内部日志记录完整 `%w` 链） |
| `KindUnavailable` | `503` | `SERVICE_UNAVAILABLE` | `Error` | 否 |

当业务层返回非 `*core.Error` 的普通 `error` 时：
- 首先按顺序检查 `context.Canceled`（映射为 `499`/日志 `Info`）与 `context.DeadlineExceeded`（映射为 `504` / `KindUnavailable`）；
- 若用户配置了自定义 `ErrorMapper`（如将 `sql.ErrNoRows` 统一映射为 `KindNotFound`），则调用映射；
- 兜底归类为 `KindInternal`，对外返回通用文案 `"internal server error"` + `request_id` + `trace_id`，向 `slog.ErrorContext` 输出低基数模板消息 `"request failed"` 与结构化 `err`、`route`、`method`、`status` 属性。
