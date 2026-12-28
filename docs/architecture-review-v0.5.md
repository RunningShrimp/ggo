# gGo v0.5 项目负责人级全面批判性审查报告

> **历史归档快照**：本文记录 v0.5 审查（`0b6b606`）时的历史状态，部分代码路径与行号对应重组前单模块布局；现行状态请以 [architecture-review-v1.6.0.md](architecture-review-v1.6.0.md) 与 [README.md](../README.md) 为准。

2026-12-26 · 对照远端 `origin/main` `0b6b606`（`tag: v0.4.0`）及当前未发布工作树候选 · Go 1.26.0 / 工具链 Go 1.27.5 (`darwin/arm64`)。

> **总裁决**：**`LOCAL-CI PASS` 是严重失真的“绿灯幻觉”，立即阻断发布。** 本轮 6 组专题交叉审计（微内核 `core`、企业组件 `kit`、工具链 `harness`、示例与业务落地 `examples`、安全/并发/供应链、竞品对标与生态战略）直接从源码复核出多起 P0 级漏洞——包括 MCP `-exec=` 任意命令执行、`git diff --output=` 任意文件覆写、`core/validator.go` `unsafe.Pointer` 不可恢复 SIGSEGV 与 8 字节越界读、RuoYi `PUT /system/user/authRole` 一键垂直提权超管、`kit/obs/metrics.go` 非法 Prometheus 语法与 `<1ms` 时延归零、`kit/auth/jwks.go` `kid` 放大 DDoS 与永久协程泄漏、`analyzer --mode=diff` 吞没编译错误。借 pre-1.0 最后低成本窗口，启动多模块拆分、6 阶段 Host 内核重构与“代码减半”架构瘦身。

---

## 1. 审查基线、门禁实测与代码量分母

### 1.1 仓库与本地 CI 状态
- **远端同步核实**：`git ls-remote origin` 确认 `origin/main` 与本地 `HEAD` 均为 `0b6b606`（`tag: v0.4.0`），无未拉取的新提交。
- **工作树现状**：存在 52 个已修改跟踪文件（+1,179 / −1,044 行）与 4 个未跟踪文件（含 [architecture-review-v0.4.md](architecture-review-v0.4.md)），保留完整候选状态作为审查对象。
- **门禁新鲜实测**：本轮直接执行 `bash scripts/ci_local.sh`，耗时 53s 返回 **`LOCAL-CI PASS`**（覆盖 `gofmt`、`go build ./...`、`go vet ./...`、`go test -race -count=1 ./...`、`ggo check --mode=audit --format=json` 0 违规、3 条依赖边界、`govulncheck -mode=binary` `./cmd/ggo` 0 漏洞）。
- **为什么该绿灯失真**：
  1. `analyzer` 的多条规则存在漏检/豁免盲区（如 GGO002 豁免 `core/` 且漏检 `%w`、GGO003 仅扫 `internal/modules/*`、GGO007 仅识别未引入的外部指标库）。
  2. [check_vuln.sh](../scripts/check_vuln.sh#L1-L15) 仅扫描 `./cmd/ggo` 二进制，对 `core`、`kit`、`examples/ruoyi`（含 `modernc.org/sqlite` 与 `golang.org/x/crypto`）覆盖率为 0%。
  3. [bench_test.go](../core/bench_test.go#L95-L138) 在循环外复用 `httptest.ResponseRecorder` 且不清空 `Header()`，掩盖了真实每请求 Header map 分配。
  4. [.golangci.yml](../.golangci.yml) 混写 v2 顶层字段与已移除的 v1 配置键，且未接入 CI 与 `ci_local.sh`。

### 1.2 精确代码量分母（排除 `testdata` 与 `evals`）

| 维度 | 包 / 目录 | 生产文件 | 生产行 | 测试文件 | 测试行 | 占框架生产比 |
|---|---|---:|---:|---:|---:|---:|
| Layer 0 | `core/` | 10 | 3,074 | 11 | 2,532 | 27.5% |
| Layer 1 | `kit/obs` | 5 | 814 | 2 | 240 | 7.3% |
| Layer 1 | `kit/auth` | 4 | 746 | 1 | 372 | 6.7% |
| Layer 1 | `kit/config` | 3 | 725 | 1 | 222 | 6.5% |
| Layer 1 | `kit/resilience` | 5 | 493 | 1 | 323 | 4.4% |
| Layer 1 | `kit/data` + `sqltx` | 3 | 295 | 1 | 242 | 2.6% |
| Layer 1 | `kit/jobs` | 1 | 246 | 1 | 315 | 2.2% |
| Layer 1 汇总 | `kit/` | 21 | **3,319** | 7 | 1,714 | **29.7%** |
| Layer 2 | `analyzer/` | 6 | 2,632 | 5 | 629 | 23.6% |
| Layer 2 | `cmd/ggo/`（含 `mcp/`、`internal/contract`） | 9 | 1,587 | 5 | 919 | 14.2% |
| Layer 2 | `testkit/` | 3 | 551 | 1 | 346 | 4.9% |
| Layer 2 汇总 | `harness` | 18 | **4,770** | 11 | 1,894 | **42.7%** |
| **框架合计** | **`core + kit + harness`** | **49** | **11,163** | **29** | **6,140** | **100.0%** |
| 示例与脚本 | `examples/` + `scripts/loadgen` | 17 | 4,882 | 16 | 2,921 | — |
| **全仓非测试 Go** | — | **66** | **16,045** | **45** | **9,061** | — |
| 前端与文档 | `examples/ruoyi/ui`（305 跟踪文件） | 192 (ui) | 28,428 | — | — | 另含 ~276MB 未跟踪 `node_modules` |
| 文档资产 | `docs/`（`.md`） | 73 | 7,137 | — | — | 历史验收与活规格混杂 |

---

## 2. 吸收并批判性升级 [architecture-review-v0.4.md](architecture-review-v0.4.md)

### 2.1 必须吸收的 5 项高价值判断
1. **诚实定位与暂缓发布**：gGo 当前是有类型 HTTP 契约、显式鉴权与本地工具链的 Go HTTP 框架，不等于开箱即用的微服务/Java 互通平台；发布前须阻断未验证候选。
2. **候选中已修复的 5 组 P0/P1 缺陷**：跨库事务串池拦截（[sqltx.go](../kit/data/sqltx/sqltx.go#L29-L40)）、订单租户隔离与值快照（[service.go](../examples/order/service.go#L68-L115)）、`jobs.Worker` 取消排空（[jobs.go](../kit/jobs/jobs.go#L167-L214)）、熔断器半开探测轮次隔离（[breaker.go](../kit/resilience/breaker.go#L100-L156)）、`testkit` 复用真实 `ServeMux` 匹配结果（[testkit.go](../testkit/testkit.go#L254-L269)）。
3. **Nacos 生命周期倒挂诊断**：准确指出 [App.Run](../core/app.go#L653-L719) 在 `net.Listen` 前执行 `OnStart`、在 `srv.Shutdown` 后执行 `OnStop`，照搬普通模块钩子会导致过早注册、过晚摘除。
4. **6 类生产阻断场景**：`kit/jobs` 内存易失且无 panic/DLQ/去重、`kit/data` 提交超时语义模糊、双套探针分裂、OpenAPI 错误码折叠进 `400`、`testkit` 与多认证方案冲突、缺目标环境容量与灾备证据。
5. **代码减半先立分母防作弊**：证明仓内 6 行字面重复仅 151 行，禁止靠删测试、压排版、向调用方转嫁样板来虚报节省。

### 2.2 v0.4 审查报告的 6 个致命盲区与保守软肋
1. **漏报多起 P0 崩溃、RCE 与越权**：未披露 MCP `-exec=` RCE、`git diff --output=` 任意文件覆写、`core/validator.go` `unsafe.Pointer` SIGSEGV 与 8 字节越界读、RuoYi `PUT /system/user/authRole` 垂直提权、`kit/obs/metrics.go` 非法 Prometheus 语法与 `<1ms` 时延归零、`kit/auth/jwks.go` `kid` 放大 DDoS 与永久协程泄漏、`analyzer --mode=diff` 吞编译错误。
2. **从未挑战「`kit/*` 零第三方依赖」教条**：[02-kit-enterprise-modules.md](design/02-kit-enterprise-modules.md#L4) 最初明确允许 `kit/*` 依赖少量成熟协议 SDK，但 [ci_local.sh](../scripts/ci_local.sh#L49-L62) 把 `core` 的零依赖扩散到整个 `kit/*`，逼出 **4 个高危残轮（~1,520 LOC）**：YAML 解析器、JWT/JWKS 验签器、Prometheus 编码器、伪分布式追踪器。
3. **淡化单 `go.mod` 供应链污染**：将 `go.mod` 污染轻描淡写为脚注并判“运行时零第三方：通过”。实测下游执行 `go get github.com/RunningShrimp/ggo/core` 时，MVS 仍将 `modernc.org/sqlite`、`modernc.org/libc`、`golang.org/x/tools`、`golang.org/x/crypto` 等 **14 个直接/间接模块（传递依赖图 27 个模块）** 拉入业务方 `go.mod`/`go.sum` 与 SBOM 扫描面。
4. **对生命周期解耦与 1 行 `Unwrap()` 过度保守**：非 HTTP 组件已反复出现（`jobs.Worker` 空 `Routes`、RuoYi 伪造 `dbHealthModule` 且漏关 DB、`obs.AdminServer` 游离于 `App.Run`、Nacos 被迫放弃 `App.Run`），却仍建议暂缓抽象；且将 1 行 `Unwrap() http.ResponseWriter` 阻断在“等待两家独立试点”。
5. **把全部分布式治理复杂度转嫁给用户 `main.go`**：对 Nacos、gRPC、OTel、Kafka、Redis 的统一回答是“应用侧自己组装启停、摘流、重连与回滚”，直接违背报告自己新增的第 9 条原则（核算转嫁给使用方的维护成本）。
6. **回避了负收益的 AI-Native 评测基线**：[evals/baseline-v2.md](../evals/baseline-v2.md#L1-L12)（65 对配对样本）显示开启 gGo Harness 后 **6 项指标有 5 项显著恶化**：

| 指标 | harness-on | harness-off | 净变化 |
|---|---:|---:|---:|
| `pass_at_1` | 0.3692 | 0.5385 | **−16.93 pp** |
| `tokens_median` | 256,035 | 227,328 | **+12.6%** |
| `seconds_median` | 338.5 | 285.2 | **+18.7%** |
| `rework_rate` | 0.9692 | 0.7385 | **+23.07 pp** |
| `violation_density` | 2.9199 | 1.8157 | **+60.8%** |
| `verify_tax_median` | 0.1 | 0.1667 | −0.0667（唯一改善） |

不先根治文档分裂、快照鸡生蛋、无脚手架与规则误报导致的负 ROI，就无法宣称“AI 原生框架”。

---

## 3. P0 / P1 缺陷总账（全量经源码交叉核实）

### 3.1 内存安全与进程崩溃（P0）
- **`core/validator.go` `rules.format` 缺 `isString` 导致不可恢复 SIGSEGV**：[validator.go](../core/validator.go#L203-L219) 直接执行 `v := *(*string)(p)`。任何非 `string` 字段（如 `time.Time` 挂 `datetime`、`int64` 挂 `uuid`、`*string` 挂 `email`）编译与启动均静默通过，请求期强转内存为字符串头触发整进程崩溃，`RecoverMiddleware` 无法捕获。
- **`core/validator.go` `makeRequiredCheck` 越界内存读 / 类型混淆**：[validator.go](../core/validator.go#L254-L255) 与 [#L290-L317](../core/validator.go#L290-L317) 的 `default` 分支把 `[1]byte`、`[16]byte`、`chan`、`func`、`complex64`、`uintptr` 送入 `numValue` 并解引用 `*(*float64)(p)`，在 1 字节数组上产生 8 字节越界读，在 16 字节数组上仅读前 8 字节。
- **`kit/jobs/jobs.go` Worker 协程无 `recover()`**：[jobs.go](../kit/jobs/jobs.go#L180-L214) 任意任务 panic 直接击垮进程，且不递减 `w.active` 导致 `OnStop` 死锁。
- **`kit/obs/admin.go` 管理端 `/readyz` 内层探测协程无 `recover()` 且超时泄漏**：[admin.go](../kit/obs/admin.go#L118-L127) 每个检查器每次探测起 2 个协程，内层无 `recover()` 可直接崩进程；慢探针超时后内层协程永久滞留。

### 3.2 STRIDE / DREAD 安全漏洞（P0 / P1）
- **[DREAD 9.6 · 垂直提权]** [examples/ruoyi/system.go](../examples/ruoyi/system.go#L1210-L1246) 与 [frontend.go](../examples/ruoyi/frontend.go#L634-L658)：`PUT /system/user/authRole` 仅声明 `core.RequireAuth()` 且未校验权限和 `role_id=1`，普通登录账号可一键给自己授予 `admin`；同期 `menu/updateSort`、`dept/updateSort`、`/system/notice*`、`user/authRole/{userId}`、`role/deptTree/{roleId}`、`menu/roleMenuTreeselect/{roleId}` 均缺失 `RequirePerm`。`data_scope` 在全仓查询中 0 接入（安全剧场）。[operlog.go](../examples/ruoyi/operlog.go#L75-L132) 解码未验签 JWT 写入 `oper_name`，匿名请求即可伪造 `"admin"` 审计日志。[main.go](../examples/ruoyi/main.go#L91) 开启 `core.WithStrictAuth(false)`。
- **[DREAD 9.2 · RCE]** [cmd/ggo/mcp/tools.go](../cmd/ggo/mcp/tools.go#L446-L461)：`ggo_run_behavior_test` 仅拦截 `..` 与绝对路径，执行 `go test -race -count=1 <target>` 未加 `--` 且未禁前导 `-`，传入 `-exec=...` 或 `-toolexec=...` 可直接执行任意命令。
- **[DREAD 9.2 · 指标基数 OOM]** [kit/obs/admin.go](../kit/obs/admin.go#L211-L212) 将原始不可信 `r.Method` 直接写入无界 `sync.Map` 指标，发送随机 HTTP Method 即触发 OOM。
- **[DREAD 9.0 · JWKS 放大 DDoS]** [kit/auth/jwks.go](../kit/auth/jwks.go#L143-L188)：singleflight 映射 `v.sf[kid]` 按攻击者可控的 `kid` 分桶，无刷新冷却、无负缓存、用无超时 `context.Background()`，N 个随机 `kid` 瞬间触发 N 次并发上游请求。
- **[DREAD 9.0 · 公网信息泄露与探针放大]** [core/health.go](../core/health.go#L49-L127)：业务监听口无条件暴露未鉴权 `/docs`（泄露编译机源码路径 `SourceFile:SourceLine` 与权限名）、`/docs/openapi.json` 与 `/readyz`（泄露底层数据库/驱动原始错误字符串且无单飞防放大）。
- **[DREAD 8.8 · 任意文件覆写]** [analyzer/run.go](../analyzer/run.go#L322)（经 CLI `--base` 与 MCP `ggo_check_diff`）：`git diff ... <base>` 缺 `--` 与前导 `-` 校验，传入 `--output=<path>` 可覆写任意文件。
- **[DREAD 8.2 · 任意文件读 & 死循环]** [cmd/ggo/mcp/tools.go](../cmd/ggo/mcp/tools.go#L469-L473) `contractSnapshot` 无目录沙箱与体积上限；[cmd/ggo/mcp/server.go](../cmd/ggo/mcp/server.go#L80-L95) 对畸形 JSON 或读错误陷入 100% CPU 死循环。
- **[DREAD 7.8 · JWT/JWKS 密码学弱点]** [kit/auth/jwt.go](../kit/auth/jwt.go#L118-L257) 与 [jwks.go](../kit/auth/jwks.go#L88-L228)：`if claims.Exp > 0` 使缺省/`0`/负数 `exp` 令牌永不过期；`hasSym && hasAsym` 未拦截；HS256 密钥下限仅 16 字节（RFC 7518 要求 ≥32B）；JWKS 允许 512 位 RSA 与 `e=1,2`、不检 HTTPS/重定向/EC 曲线点、单个不支持 JWK 导致全量刷新失败、`go v.refreshLoop()` 无 `Close()` 永久泄漏。
- **[DREAD 7.0 · Web 输入与 CSRF]** [core/binder.go](../core/binder.go#L367) 不校验 `Content-Type: application/json`，结合 Cookie 认证方案构成简单请求 CSRF；`core/` 无安全响应头却关闭 `SetEscapeHTML(false)`；`MaxBodyMiddleware` 在 `0 <= ContentLength <= limit` 时跳过包装，易被用户解压中间件绕过。

### 3.3 并发、生命周期与协议正确性（P0 / P1）
- **SIGTERM 第 0ms 关队列竞态**：[core/app.go](../core/app.go#L653-L719) 把 `signal.NotifyContext` 直接传给 `StartModules(ctx)`，而 [kit/jobs/jobs.go](../kit/jobs/jobs.go#L176) 用 `AfterFunc(ctx, w.closeQueue)` 监听它——排空窗口内所有在途 HTTP 调用 `Enqueue()` 全部失败返回 `503 ErrQueueClosed`。同期默认 `drainDelay == 0`、`time.Sleep(drainDelay)` 不可中断且不扣减 `shutdownTimeout`。
- **`kit/data` 事务与 Savepoint 故障**：[data.go](../kit/data/data.go#L76-L129) 嵌套 Savepoint 缺 `recover()`、硬编码 `"RELEASE "`（破坏 MySQL）、回滚误用已取消 `ctx`、`withTimeout` 每次 Commit/Rollback 额外起协程与 `time.After`；旧 `sqltx.NewContext` 置 `db: nil` 可绕过跨池隔离；`DBTX` 缺 `PrepareContext`（不兼容 `sqlc`）；缺 `IsolationLevel`/`ReadOnly`。
- **`kit/obs/metrics.go` 非法语法与失真**：[metrics.go](../kit/obs/metrics.go#L101-L246) `RenderGauge` 参数颠倒输出 `{labels}name value`；无标签或空标签值 Histogram 输出 `{,le="0.005"}`；`uint64(v*1000)` 把 `<1ms` 时延截断为 `0` 且负数下溢；每次 `LoadOrStore` 无条件堆分配对象（Histogram 每次新建 11 元素 `[]atomic.Uint64` 立刻丢弃）；`Gauge.Add` 漏校验标签数致抓取 panic。
- **`kit/obs/trace.go` 与 `obs.go`**：无 OTLP 导出；W3C `traceparent` 接受大写与非法版本 `ff`；raw `r.URL.Path` 作 span 名；与 `core` `RequestID`/`TraceID` 脑裂；PII 脱敏仅 6 键且 `traceHandler.Handle` 未 `r.Clone()`；`Now` 为死代码。
- **`kit/config` 违背 Fail-Fast 与脱敏漏洞**：[config.go](../kit/config/config.go#L128-L170) 与 [#L353-L407](../kit/config/config.go#L353-L407) `setScalar` 静默吞掉 env/default 解析错误（`time.Duration` 字符串失败变 `0`）；`Redact` 仅递归值类型 `struct`，漏掉 `*Struct`/`[]Struct`/`map`；`validate.go` 把 `float64` 强转 `int64`；`yaml.go` 不支持结构体切片、标准块序列缩进、流式语法、多行与转义；未实现 `os.Root`。
- **`kit/resilience` 限流与熔断漏洞**：[ratelimit.go](../kit/resilience/ratelimit.go#L73-L151) 全局桶先于单 key 桶扣减（噪声邻居饿死全局）、`NaN` 速率禁用限流、LRU 驱逐绕过、全局 `sync.Mutex`、明文 429 与 `Retry-After: 0`；熔断器仅连续失败且半开探测饥饿。
- **`core` 设计与语义硬伤**：
  - [app.go](../core/app.go#L294-L301)：`RecoverMiddleware` 在 `RequestID` 与 `AccessLog` 外层 → 每次 panic 日志与 500 响应的 `request_id` 为空且跳过访问日志与池归还；
  - [app.go](../core/app.go#L502-L520)：`Principal` 不写入 `r.Context()` 且中间件全在 Auth 前 → `core.Raw` 丢身份，无法写租户限流/审计中间件；
  - [middleware.go](../core/middleware.go#L108-L130) 与 [admin.go](../kit/obs/admin.go#L220-L232) 的 `statusWriter` 均缺 `Unwrap()`，破坏 `http.ResponseController`（`Flush`/`Hijack`/`SetWriteDeadline`）与 `sendfile`；
  - [app.go](../core/app.go#L356) 禁止 `GET /`，剥离方法注册 `ServeMux` 破坏 Go 1.22 路由优先级，`mountSystemRoutes` 静默劫持业务 `GET /healthz`；
  - [error.go](../core/error.go#L142-L158) 与 [#L205-L225](../core/error.go#L205-L225)：`With*` 原地修改 `*Error` 致并发竞态、`context.DeadlineExceeded` 优先级覆盖业务错误、499 按 `Error` 级别刷警报；
  - [schema.go](../core/schema.go#L39-L260)：每请求未缓存反射、忽略 `WithResponseEnvelope(true)`、丢匿名嵌入结构体、向 `apiKey`/`http` 输出非空权限数组（违背 OpenAPI 3.1 §4.8.30）、`204` 带 body schema、`[]byte` 变整数数组、`Errors(...)` 折叠进 `400` 文案；
  - [validator.go](../core/validator.go#L40-L66)：静默丢非法规则、死代码 `dive`、字节计长、零值放行 `gt=0`、`[]Struct`/`*T` 漏校验、弱 `url`。

### 3.4 规格漂移、工具链失真与示例问题
- **绑定标签语法分裂**：[core-api-spec.md](core-api-spec.md#L147-L153) 写 `path:"id" query:"page" default:"1"`，而 `core/binder.go` 只认 `bind:"path:id"` / `bind:"query:page,default=1"`。
- **`analyzer` 失真**：`--mode=diff` 过滤掉非变更文件的 `GOCOMPILE` 错误可假绿；全仓双遍 `packages.Load`；GGO002 漏 `%w` 且豁免 `core/`；GGO003 仅扫 `internal/modules/*`（连 `AGENTS.md` V-3 所列 `kit/data/data_test.go` 都未扫描）；GGO004 错析真实 `core.Raw`；GGO005 漏 `*core.Context`；GGO007 对 `kit/obs` 失明却误伤 OTel Trace；GGO008 禁空格导致标准 `// ggo:allow GGO008` 失效；`analyzer/impact.go`（690 行）零生产调用且把未改上下文行当变更行；`analyzer/config.go` 是第 2 个手写 YAML 解析器；存在 3 套不一致的豁免指令解析器。
- **`cmd/ggo` 失真**：3 套 OpenAPI 快照加载器分歧；`mcp/tools.go` `ggo_endpoint_inspect` 按虚构 `g.Get(...)` 解析导致真实 `core.Get(v1, ...)` 丢失全部分组前缀；`docs.go` 见路径含 `"password"`/`"secret"` 即拒导出；`delta.go` `x-source-digest` 逻辑写反且盲区覆盖 Envelope 与 `core.Errors` 删除。
- **`testkit` 失真**：与 `core.WithAuthScheme` 彻底互斥，与 `WithSecuritySchemes` 叠加致 OpenAPI 503；缺 `t.Helper()`；`Decode` 盲拆 `"data"` 键并 3 次序列化破坏 `>2^53` 的 `int64`；`testkit/clock.go`（51 行）为 100% 孤儿代码。
- **示例与卫生债**：`examples/order` 为单 `package main`（零 `context.Context` 透传、直连 `*OrderRepo`、HTTP 标签与 `*core.Error` 渗入业务层）；`examples/orderkit` 伪装配（缺 `kit/data`、列表恒空、按 `IP:Port` 限流、`jobs` 丢失追踪上下文）；`examples/migration` 存在 `OrderStore.Get` 并发指针竞态；`examples/ruoyi` DB 池永不关闭且多处接口与仓内 Vue UI 契约断裂；`kit/auth/.gocache/*` 与 260 个 `evals/results-v2/*` 被提交进 Git。

---

## 4. 对标世界级先进框架能力矩阵

| 维度 | gGo 当前真实差异化优势 | 对标 Huma v2 / Kratos / go-zero / Chi / GoFrame v2 / Spring Boot+Alibaba / FastAPI / NestJS / ASP.NET Core 的差距 |
|---|---|---|
| **单体业务开发效率** | 泛型强类型 Handler + 零端口内存 `testkit` + 启动期 fail-closed 鉴权。 | 缺 `ggo new`/`gen` 脚手架、禁 `GET /`、无 multipart/文件/SSE/WebSocket、无 Swagger/Scalar UI、OpenAPI 无 `$ref`/分状态码错误/SDK 生成、`kit/data` 无迁移/`pgx`/`gorm`/`sqlc(PrepareContext)`、`kit/config` 无热更新、无安全头/CORS/可信代理。 |
| **分布式与 Java/Nacos 生态** | 标准 `http.Handler`、基础熔断/限流/重试骨架。 | 单 HTTP 中心化 `App.Run` 无法承载 gRPC/Connect/MQ/Admin/Cron 并行传输；无 Registry/Discovery/ConfigSource SPI；无跨传输统一中间件；无真实 OTel/Prom 导出；无分布式限流/Outbox/出站超时预算。 |
| **AI 原生与工程治理** | `go/analysis` 机械门禁理念正确（仅 ASP.NET Core Analyzers 可比）。 | `evals/baseline-v2.md` 实测负收益（`pass@1` −16.93 pp）；文档与代码标签割裂、`ggo map`/`docs` 强依赖手导快照、`ggo check` 不跑受影响测试、无一次过门禁的切片模板。 |

---

## 5. 原则合规终审（原 8 条 + 新增第 9 条）

| 原则 | 裁定 | 关键证据 |
|---|---|---|
| 1. `core` 零第三方依赖 | 形式通过，模块图失守 | 单 `go.mod` 把 14 个直接/间接模块拖给 `core` 下游；错把限制扩到 `kit/*` 催生 4 个残轮。 |
| 2. 禁 `init()` 与可变全局依赖 | 名实不符 | `GGO003` 仅扫 `internal/modules/*` 且仅查 3 指针类型；`ggo009` 自身有可变包级 Flag。 |
| 3. 校验构造器用返回 `error` 的函数选项 | 流于形式 | 全部 `kit/*` Option 返回空值，留 11 个僵尸导出 `*Config`，未防 `nil` Option panic，3 个工厂因不叫 `New*` 绕过。 |
| 4. 显式鉴权 | 业务路由通过，系统与示例失守 | 4 系统路由绕过 `Router`；`Raw` 丢 `Principal`；RuoYi 开 `WithStrictAuth(false)` 且存在提权。 |
| 5. 错误只处理一次 | 部分失守 | `GGO002` 豁免 `core/` 且漏 `%w`；`core` 401/403/400 根因零日志；`kit/config` 与 `kit/jobs` 多处吞错。 |
| 6. 热路径零反射 | 半真半假且 ROI 倒挂 | `/docs/openapi.json`、数值解析错误与 `encoding/json` 仍反射；913 行 `unsafe` 引入 SIGSEGV/OOB 漏洞。 |
| 7. 资源有界 | 违背 | `jwks` 永久协程泄漏与 `kid` 放大、`readyz` 探针无界与卡死泄漏、`r.Method` 基数 OOM、`writeSuccess` 无响应缓冲上限。 |
| 8. 安全默认（Fail-Closed） | 多处违背 | 公网暴露 `/docs` 与原始 `/readyz` 错误、缺 `exp` 永久有效、无 `Content-Type` 校验、无安全头、403 泄露权限名。 |
| **9. 每一行代码都是负担** | **严重违背** | 1,520 行残轮、690 行死 `impact.go`、51 行孤儿 `clock.go`、2 YAML 解析器、3 快照加载器、3 结构体遍历器、3 指令解析器、28.4k 行 vendored UI、73 篇 Docs。 |

---

## 6. SOLID / LoD / CARP / DRY / Clean Arch / 适度 DDD 诊断摘要

- **SRP**：731 行 `core.App` 混装选项、模块生命周期、路由编译、HTTP 流水线、双认证与契约快照；`examples/ruoyi` 2,641 行双文件混装 HTTP、授权、bcrypt 与 SQL。
- **ISP & CARP**：`core.Module` 强迫非 HTTP 组件（`jobs.Worker`、DB、Nacos）伪造空 `Routes(*Router)`；应拆为 `host.Component` + `host.Transport` 组合。
- **OCP & 封装**：`binder`/`validator`/`schema` 硬编码 switch 不支持 `TextUnmarshaler` 或自定义编解码；`core.Error` 字段可写且 `With*` 原地修改；`App.SetReady` 无运行期状态保护。
- **DIP & Clean Arch & 适度 DDD**：`examples/order` 服务层直依 `*OrderRepo`、`core.Principal`、`*core.Error` 与 HTTP DTO，无 `context.Context`；须改为 `domain`（聚合根/不变量/Port 接口）+ `app`（用例编排）+ `adapter`（HTTP/gRPC/SQL/LocalOrRemote Pricing）。仅在强不变量写模型使用 DDD，读侧保持直查。
- **DRY & LoD**：合并 3 套结构体遍历器、3 套快照加载器、3 套指令解析器、2 套探针与 2 套 `statusWriter`；`openAPIDocument` 不再穿透 `e.plan.steps`。

---

## 7. 「砍掉一半代码但不影响功能」的精确账本

| 层级 | 当前生产 Go | 核心瘦身举措（零删测试、零压排版、零转嫁样板） | 目标行 | 净削减 |
|---|---:|---|---:|---:|
| `kit/` | 3,319 | 删 4 个残轮（YAML/JWT/JWKS/Prom/Trace）与 11 个僵尸 Config + 203 行伪 Option 胶水 + `jobs` 空 `Routes`；成熟能力迁出 `contrib/*` | ~1,220 | −2,099 (−63.2%) |
| `analyzer/` | 2,632 | 删死 `impact.go` (690)；`inspect.Analyzer` + 统一指令解析精简 `rules.go`；`ggo.json` 替代第 2 YAML 解析器；合并双遍 `packages.Load` | ~1,080 | −1,552 (−59.0%) |
| `cmd/ggo/` | 1,587 | 合并 3 快照加载器；删失真 AST `endpointInspect`；官方 `modelcontextprotocol/go-sdk` 替代手写 `mcp/server.go`；精简冗余输出逻辑并腾预算给 `new`/`gen` | ~850 | −737 (−46.4%) |
| `testkit/` | 551 | 删孤儿 `clock.go` (51)；精简 `assert.go` 盲拆与手写辅助函数；修复多认证兼容 | ~340 | −211 (−38.3%) |
| `core/` | 3,074 | OpenAPI 迁 `contrib/openapi`、统一探针、合并双认证；合并 3 遍历器与 4× `ErrorKind` switch；用安全启动期 `reflect.FieldByIndex` 替换 913 行高危 `unsafe` 引擎（若保留 `unsafe` 则约 2,150 行） | ~1,500–1,950 | −1,124 ~ −1,574 |
| **框架合计** | **11,163** | **削减死代码、残轮、重复解析器与 `unsafe` 过度设计** | **~4,990–5,440** | **−5,723 ~ −6,173 (−51.3% ~ −55.3%)** |

仓级理解成本额外减负：移出 `examples/ruoyi/ui`（−28,428 行 / 305 文件 / 276MB `node_modules`），清理 Git 跟踪的 `kit/auth/.gocache/*` 与 260 个 `evals/results-v2/*`，将 73 篇 Markdown（7,137 行）归档收敛为 5 份与 CI 同步校验的活文档。

---

## 8. 后续 SDD 规格与实施计划导航

- 总索引与执行协议：[docs/sdd/README.md](sdd/README.md)
- 架构宪法与硬性约束：[docs/sdd/constitution.md](sdd/constitution.md)
- 微内核 `core` 与 SPI 规格：[docs/sdd/01-core-host-and-spi-spec.md](sdd/01-core-host-and-spi-spec.md)
- 精简 `kit`、`contrib` 与生态演进规格：[docs/sdd/02-kit-contrib-and-ecosystem-spec.md](sdd/02-kit-contrib-and-ecosystem-spec.md)
- 工具链、安全与评测门禁规格：[docs/sdd/03-harness-security-and-eval-spec.md](sdd/03-harness-security-and-eval-spec.md)
- 分阶段实施计划（T0.1–T2.5）：[docs/sdd/04-implementation-plan.md](sdd/04-implementation-plan.md)
