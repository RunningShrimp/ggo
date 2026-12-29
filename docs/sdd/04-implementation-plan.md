# gGo v0.5 / v1.0 激进重构与治理实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 在 pre-1.0 窗口内，分 3 个阶段（Stage 0 止血 → Stage 1 v0.5 激进重组与代码减半 → Stage 2 v0.6 生态落地与 AI 正 ROI 验收）消灭全部已验证 P0/P1 安全与稳定性缺陷，完成 `go.work` 多模块拆分、6 阶段 `Host` 内核、精简 `kit/*` 与独立 `contrib/*`，并将框架五模块非测试 Go 代码从 `11,163` 行（Stage 0 `11,729`）削减至 `≤ 8,050` 行（v0.6-rc 实测 `7,969`；经 Ruling S1-9/S1-11/S2-6 如实计入 v0.5/v0.6 净增能力，另移出 `ruoyi/ui` −28,428 行与 `evals/results-v2` −260 个跟踪文件）。

**Architecture:** 采用四层严格单向多模块架构：`core/`（`host`, `contract`, `spi`, `httpx`，100% 标准库）→ `kit/`（仅 `core` + stdlib，零协议残轮）→ `contrib/*`（各适配器独立 `go.mod` 封装成熟 OSS SDK）→ `examples/`（独立 `go.mod`）；开发/CI 工具层（`testkit/`, `analyzer/`, `cmd/ggo/`）旁路隔离，绝不进入运行时依赖图。

**Tech Stack:** Go 1.26.0+（工具链 Go 1.27.5）、`net/http` (`ServeMux` / `ResponseController`)、`log/slog`、`os.Root`、`testing/synctest`、`golang.org/x/tools/go/analysis`、`github.com/modelcontextprotocol/go-sdk/mcp`、`gopkg.in/yaml.v3`、`nacos-sdk-go/v2`、`go.opentelemetry.io/otel`、`prometheus/client_golang`、`jackc/pgx/v5`、`nats.go`、`go-redis/v9`、`google.golang.org/grpc`。

**Spec:** [架构宪法](constitution.md) · [规格 01：core 与 SPI](01-core-host-and-spi-spec.md) · [规格 02：kit、contrib 与生态](02-kit-contrib-and-ecosystem-spec.md) · [规格 03：工具链、安全与评测](03-harness-security-and-eval-spec.md) · [审查报告 v0.5](../archive/architecture-review-v0.5.md)

## Global Constraints

- P1：`core/` 零第三方依赖——独立外部工程 `go get github.com/RunningShrimp/ggo/core` 后 `go list -m all` 含 **0 个外部模块**。
- P2：禁 `func init()` 与可变包级依赖——`GGO003` 覆盖全仓生产与测试包，豁免须 `// ggo:allow GGO003 <reason>`。
- P3：全部带校验构造器使用返回 `error` 的函数选项（`Option func(*cfg) error`），防御 `nil` option，禁僵尸导出 `*Config`。
- P4：所有业务端点（含 `Raw`）显式声明鉴权策略；`Principal` 写入 `r.Context()`；业务监听口默认关闭 `/docs`、`/docs/openapi.json` 及明细 `/readyz`。
- P5：错误单一处理——包装返回或边界单次记日志，禁既记日志又返回，禁吞错；`GGO002` 不豁免 `core/` 且拦截 `%w`。
- P6：安全优先——禁在 `core/` 引入无安全证明的 `unsafe.Pointer` 类型强转；绑定/校验与 OpenAPI 元数据均在启动期预编译/缓存。
- P7：资源有界可取消——每个 goroutine 必须有退出信号、`WaitGroup` 与 `recover()`；停机共享单一截止时间。
- P8：Fail-Closed——HS256 ≥32B、RSA ≥2048 位、`e>=3` 奇数、强制 `exp`、禁对称/非对称混用、JWKS 强制 HTTPS 与禁重定向；CLI/MCP 参数白名单 + `--` 隔离 + `os.Root`。
- P9：每一行代码都是负担——禁止在 `kit/` 手写 RFC 协议/加密轮子；禁止删测试/压排版/转嫁样板来虚降 LOC；框架五模块非测试 Go **≤ 8,050 行**（经 Ruling S1-9/S1-11/S2-6：`core ≤ 2,800`、`kit ≤ 2,300`、`analyzer ≤ 1,100`、`cmd/ggo ≤ 1,500`、`testkit ≤ 350`）。
- 最低 Go 版本 `1.26.0`；示例与接口均使用 `any` 而非 `interface{}`；文档禁止出现双花括号占位符。

## Review Focus

以下 5 类隐性失效模式最容易在边缘输入咬伤真实使用者，每条均已在下方对应 Task 中绑定回归测试：
1. **非法/恶意结构体 Tag 组合**：非 `string` 字段挂 `datetime`/`uuid`/`email`、`[1]byte` 挂 `required`、拼错的 `requried`/`min=abc`、嵌套指针与切片 `dive` → 绑定 `T0.1`、`T1.3`。
2. **SIGTERM 并发停机竞态**：在途 HTTP 请求调用 `jobs.Enqueue`、Nacos 摘流滞后、已取消 `ctx` 触发 SQL/Savepoint 回滚、二次信号强退 → 绑定 `T0.4`、`T1.2`、`T1.4`。
3. **不可信网络与工具输入边界**：随机 HTTP Method 洪泛指标、随机 `kid` 洪泛 JWKS、含 `..`/前导 `-`/`-exec=`/`--output=` 的 MCP/CLI 参数、非 `application/json` 的 Cookie 请求 → 绑定 `T0.2`、`T0.5`、`T1.3`、`T2.4`。
4. **多认证/多模块边界交叉**：`testkit` + `WithAuthScheme`、鉴权 `Raw` 读取 `Principal`、多库异池 `TxManager`、独立外部 `go.mod` `go get .../core` → 绑定 `T1.1`、`T1.3`、`T1.6`。
5. **前后端与跨语言契约漂移**：`WithResponseEnvelope(true)` 下 OpenAPI 与 `delta` 一致性、`ErrorSpec` 删码检测、Java/Nacos 配置非法热更保留旧值 → 绑定 `T2.1`、`T2.2`、`T2.4`。

---

## Stage 0：P0 紧急止血（不破包路径，先灭全部崩溃/RCE/提权/非法监控）

### Task T0.1: 修复 `core/` 内存安全漏洞、中间件顺序、`Unwrap()` 与 `Raw` 身份透传

**Files:**
- Modify: `core/validator.go`, `core/middleware.go`, `core/app.go`, `core/context.go`, `core/error.go`
- Test: `core/validator_safety_test.go`, `core/app_test.go`, `core/middleware_test.go`

**Interfaces:**
- Produces: `contract.ContextWithPrincipal(ctx, p)` / `PrincipalFromContext(ctx)`（Stage 0 先放 `core/context.go`）；`statusWriter.Unwrap() http.ResponseWriter`；`makeValidators` 对非 `string` 格式规则及未知/畸形规则启动期报错。

- [ ] **Step 1: 编写失败回归测试**
  - `TestValidatorRejectsFormatOnNonString`：`time.Time` 挂 `datetime`、`int64` 挂 `uuid`、`*string` 挂 `email` 时 `NewApp` 必返回 error。
  - `TestValidatorArrayRequiredNoOOB`：`[1]byte` 与 `[16]byte` 挂 `required` 在 `-race` 下准确判定零值/非零值且无越界读。
  - `TestValidatorRejectsUnknownRuleAndRuneLength`：`validate:"requried"` 与 `validate:"min=abc"` 启动期失败；`"张三"` 满足 `max=2`。
  - `TestPanicHasRequestIDAndAccessLog`：触发 panic 返回 500 JSON，`request_id` 等于 `X-Request-Id` 响应头且访问日志记录该请求。
  - `TestRawFlushAndPrincipal`：`Raw` 端点同时验证 `http.NewResponseController(w).Flush()` 成功及 `PrincipalFromContext(r.Context())` 返回主体。
  - `TestErrorImmutabilityAndResolvePrecedence`：并发对包级哨兵调用 `WithHint` 无竞态；业务 `*Error` 包装 `context.DeadlineExceeded` 不被 504 覆盖。
- [ ] **Step 2: 运行测试确认红灯**
  - Run: `go test -race -v ./core -run "TestValidatorRejects|TestValidatorArray|TestPanicHas|TestRawFlush|TestErrorImmutability"`
  - Expected: 全部 FAIL（复现现状缺陷）。
- [ ] **Step 3: 最小修复实现**
  - `core/validator.go`：`rules.format` 加 `isString` 检查与编译期报错；`makeRequiredCheck` 对 `reflect.Array`/`complex`/`chan`/`func`/`uintptr` 做安全分支处理（禁止 `default: *(*float64)(p)`）；`parseValidateRules` 返回 `error` 并对未知/畸形规则报错；`strLen` 改 `utf8.RuneCountInString`；`url` 改用 `net/url.ParseRequestURI`。
  - `core/middleware.go`：调整 `NewApp` 中间件序为 `RequestID -> AccessLog(defer 归还池) -> Recover(检查 committed) -> MaxBody(始终包装)`；为 `statusWriter` 增加 `Unwrap() http.ResponseWriter`；跳过 `1xx` 锁定 `committed`。
  - `core/app.go` & `core/context.go`：Auth Gate 将 `Principal` 写入 `r.Context()` 供 `Raw` 与后置中间件读取；`core/error.go` 将 `With*` 改为返回浅拷贝并调整 `ResolveError` 优先级与 `499` 日志级别为 `Info`。
- [ ] **Step 4: 验证通过**
  - Run: `go test -race -count=1 ./core/...`
  - Expected: PASS。
- [ ] **Step 5: 提交**
  - `git add core/ && git commit -m "fix(core): patch validator unsafe bugs, middleware order, Unwrap and Raw principal"`

### Task T0.2: 修复 MCP RCE、任意文件覆写/读、死循环与 `analyzer --mode=diff` 假绿

**Files:**
- Modify: `cmd/ggo/mcp/tools.go`, `cmd/ggo/mcp/server.go`, `analyzer/run.go`
- Test: `cmd/ggo/mcp/security_test.go`, `analyzer/run_test.go`

**Interfaces:**
- Produces: 安全的 `runBehaviorTest(target)`、`contractSnapshot(path)`、`ChangedFiles(root, base)` 与基于行切分的 `Server.Serve`。

- [ ] **Step 1: 编写失败安全回归测试**
  - `TestRunBehaviorTestBlocksFlags`：传入 `"-exec=sh -c id"`、`"-toolexec=id"`、`"std"`、`"../x"` 均被拒绝。
  - `TestContractSnapshotConfinedToRoot`：传入 `/etc/hosts` 或 `../../secret.json` 及 `>8MiB` 文件均被拒绝。
  - `TestMCPServeHandlesMalformedJSONWithoutLoop`：喂入坏 JSON `{bad` 后在 100ms 内返回 `-32700` 并正常处理下一行合法 `ping` 请求。
  - `TestChangedFilesRejectsGitOption`：`base="--output=/tmp/pwn"` 返回错误且不创建文件。
  - `TestDiffModeNeverDropsCompileErrors`：未修改文件含编译错误时 `ModeDiff` 必返回 `passed: false` 且含 `GOCOMPILE`。
- [ ] **Step 2: 运行测试确认红灯**
  - Run: `go test -race -v ./cmd/ggo/mcp ./analyzer -run "TestRunBehavior|TestContractSnapshot|TestMCPServe|TestChangedFiles|TestDiffModeNever"`
  - Expected: FAIL。
- [ ] **Step 3: 最小修复实现**
  - `cmd/ggo/mcp/tools.go`：`runBehaviorTest` 校验正则 `^\.(/[a-zA-Z0-9._-]+)*(/\.\.\.)?$` 并传 `"--"`；`contractSnapshot` 使用 `os.OpenRoot(s.opts.Root)` 与 `io.LimitReader(..., 8<<20)`；`cmd/ggo/mcp/server.go` 改用 `bufio.Reader.ReadBytes('\n')` 并在非 `io.EOF` I/O 错误时立即返回错误。
  - `analyzer/run.go`：`ChangedFiles` 严拒前导 `-`、传 `-c core.quotepath=false` 与 `--`；`Run` 中 `GOCOMPILE` 不受 `changed` 过滤，且 `applyBaseline` 先于 `changed` 过滤。
- [ ] **Step 4: 验证通过**
  - Run: `go test -race -count=1 ./cmd/ggo/... ./analyzer/...`
  - Expected: PASS。
- [ ] **Step 5: 提交**
  - `git add cmd/ggo/mcp analyzer/run.go analyzer/run_test.go && git commit -m "fix(harness): patch MCP/git argument injection, snapshot traversal and diff compile swallow"`

### Task T0.3: 修复 `examples/ruoyi` 垂直提权、审计伪造、DB 泄漏与 `examples/migration` 竞态

**Files:**
- Modify: `examples/ruoyi/system.go`, `examples/ruoyi/frontend.go`, `examples/ruoyi/operlog.go`, `examples/ruoyi/main.go`, `examples/migration/migration.go`, `examples/migration/legacy/legacy.go`
- Test: `examples/ruoyi/security_regression_test.go`, `examples/migration/replay_test.go`

**Interfaces:**
- Consumes: `T0.1` 的 `PrincipalFromContext(r.Context())`。

- [ ] **Step 1: 编写失败安全回归测试**
  - `TestAuthRoleRequiresPermissionAndProtectsAdmin`：低权限用户调用 `PUT /system/user/authRole?userId=2&roleIds=1` 返回 403；普通管理员不可授予 `role_id=1` 或篡改 `user_id=1`；`updateSort`/`notice` 写操作缺权限返回 403。
  - `TestOperLogRejectsForgedUnsignedJWT`：匿名请求携带伪造未验签 JWT 调用写接口不得记入 `oper_name="admin"`。
  - `TestMigrationOrderStoreNoDataRace`：并发 `Get` + `Cancel` 在 `-race` 下零竞态。
- [ ] **Step 2: 运行测试确认红灯**
  - Run: `go test -race -v ./examples/ruoyi ./examples/migration -run "TestAuthRole|TestOperLog|TestMigrationOrderStore"`
  - Expected: FAIL（越权返回 200、审计伪造写入、并发触发 RACE）。
- [ ] **Step 3: 最小修复实现**
  - 为 `authRole`、`updateSort`、`notice`、`deptTree`、`roleMenuTreeselect` 补齐对应 `core.RequirePerm(...)` 并在处理函数内保护 `user_id==1` 与 `role_id==1`；`main.go` 恢复 `core.WithStrictAuth(true)` 并注册 `bundle.Stop` 作为 `OnStop`；`operlog.go` 改从 `PrincipalFromContext(r.Context())` 读取已认证主体并使用 `context.WithoutCancel(r.Context())`；`examples/migration` 仓储 `Get` 返回值快照拷贝。
- [ ] **Step 4: 验证通过**
  - Run: `go test -race -count=1 ./examples/ruoyi/... ./examples/migration/...`
  - Expected: PASS。
- [ ] **Step 5: 提交**
  - `git add examples/ruoyi examples/migration && git commit -m "fix(examples): patch ruoyi priv-esc, forged operlog, DB leak and migration race"`

### Task T0.4: 修复 `kit/jobs`、`kit/obs/admin.go` Panic 隔离与 `kit/data` Savepoint 回滚

**Files:**
- Modify: `kit/jobs/jobs.go`, `kit/obs/admin.go`, `kit/data/data.go`
- Test: `kit/jobs/jobs_test.go`, `kit/obs/obs_test.go`, `kit/data/data_test.go`

- [ ] **Step 1: 编写失败回归测试**
  - `TestWorkerRecoversPanicAndContinues`：首任务 panic 后 Worker 不崩进程且继续处理后续任务、`OnStop` 正常返回。
  - `TestAdminReadyzRecoversPanic`：管理端探针 panic 时返回 503 且进程存活。
  - `TestSavepointPanicRollbackAndCanceledCtx`：Savepoint 内 panic 必回滚子事务且保留外层事务可继续提交；SQL 语句使用 `ROLLBACK TO SAVEPOINT` / `RELEASE SAVEPOINT`；外层 `ctx` 已取消时 `tx.Rollback` 仍用 `context.WithoutCancel(ctx)` 执行完毕。
- [ ] **Step 2: 运行测试确认红灯**
  - Run: `go test -race -v ./kit/jobs ./kit/obs ./kit/data -run "TestWorkerRecovers|TestAdminReadyzRecovers|TestSavepointPanic"`
  - Expected: FAIL。
- [ ] **Step 3: 最小修复实现**
  - `kit/jobs/jobs.go`：`loop`/`run` 补 `defer recover()` 并确保 `w.active` 递减；`kit/obs/admin.go`：探测协程补 `defer recover()` 与完整 `http.Server` 超时；`kit/data/data.go`：Savepoint 改标准 SQL `ROLLBACK TO SAVEPOINT` / `RELEASE SAVEPOINT` 并加 `defer recover()`，`Rollback` 传入 `context.WithoutCancel(ctx)`。
- [ ] **Step 4: 验证通过**
  - Run: `go test -race -count=1 ./kit/jobs/... ./kit/obs/... ./kit/data/...`
  - Expected: PASS。
- [ ] **Step 5: 提交**
  - `git add kit/jobs kit/obs/admin.go kit/obs/obs_test.go kit/data && git commit -m "fix(kit): isolate panics in jobs/admin and fix savepoint rollback semantics"`

### Task T0.5: 修复 `kit/obs/metrics.go`、`kit/auth`（JWKS/JWT）与 `kit/resilience` 限流 P0

**Files:**
- Modify: `kit/obs/metrics.go`, `kit/obs/admin.go`, `kit/auth/jwks.go`, `kit/auth/jwt.go`, `kit/resilience/ratelimit.go`, `kit/resilience/maxinflight.go`
- Test: `kit/obs/metrics_test.go`, `kit/auth/auth_test.go`, `kit/resilience/resilience_test.go`

- [ ] **Step 1: 编写失败回归测试**
  - `TestMetricsValidPrometheusAndSubMsSum`：断言 `RenderGauge` 指标名在标签之前、0 标签 Histogram 无 `{,le=` 前导逗号、`0.0005s` 观测不归零、`Gauge.Add` 标签失配早报错、非法 `r.Method` 归一化为 `"OTHER"`。
  - `TestJWKSRejectsKidFloodAndCloses`：100 个不同随机 `kid` 仅触发 1 次上游刷新；含 `OKP`/`use:"enc"` 的 JWKS 不阻塞合法 RSA/EC 密钥；`Close()` 退出刷新协程；拒绝 512 位 RSA 与 HTTP URL。
  - `TestJWTRequiresExpAndForbidsAlgMix`：无 `exp` 令牌被拒；同时配 `HS256`+`RS256` 构造期报错；`<32` 字节 HS256 密钥被拒。
  - `TestRateLimitKeyBeforeGlobalAndNaN`：`NaN` 速率构造期报错；单一超限 key 不扣减全局桶；429 返回 JSON 且 `0.2s` 的 `Retry-After` 为 `1`。
- [ ] **Step 2: 运行测试确认红灯**
  - Run: `go test -race -v ./kit/obs ./kit/auth ./kit/resilience -run "TestMetricsValid|TestJWKSRejects|TestJWTRequires|TestRateLimitKey"`
  - Expected: FAIL。
- [ ] **Step 3: 最小修复实现**
  - `metrics.go` 修复 `RenderGauge` 参数序、`promLabels`/`injectLE`、`sum` 改用 `atomic.Uint64` 存 `math.Float64bits` CAS 累加、`Load` 快路径避免命中时堆分配、`HTTPMetricsMiddleware` 对 `r.Method` 做标准 HTTP 方法白名单归一；`jwks.go` 改单槽位 singleflight + 冷却 + 负缓存 + 强制 HTTPS/禁重定向 + `RSA>=2048`/`e>=3` + 跳过不支持 JWK + `Close()`；`jwt.go` 强禁 `hasSym && hasAsym`、强制 `exp > 0`、HS256 ≥32B；`ratelimit.go` 先判单 key 再扣全局、拒绝 `NaN`/`Inf`、`math.Ceil` `Retry-After` 与 JSON 429。
- [ ] **Step 4: 验证通过**
  - Run: `go test -race -count=1 ./kit/obs/... ./kit/auth/... ./kit/resilience/...`
  - Expected: PASS。
- [ ] **Step 5: 提交**
  - `git add kit/obs kit/auth kit/resilience && git commit -m "fix(kit): fix prometheus syntax/OOM, JWKS DDoS/leak, JWT checks and ratelimit bypass"`

### Task T0.6: 仓库卫生、供应链扫描、`golangci-lint` v2 与基准测试止血

**Files:**
- Modify: `.golangci.yml`, `scripts/check_vuln.sh`, `core/bench_test.go`, `.github/workflows/ci.yml`, `.github/workflows/bench.yml`
- Remove from Git tracking: `kit/auth/.gocache/README`, `kit/auth/.gocache/trim.txt`

- [ ] **Step 1: 清理跟踪缓存与修复配置**
  - `git rm --cached kit/auth/.gocache/README kit/auth/.gocache/trim.txt`（并在 `.gitignore` 确认 `.gocache/` 生效）。
  - 将 `.golangci.yml` 修正为合法 v2 配置（移除 `gosimple` 与旧 `linters-settings`）并接入 `scripts/ci_local.sh` 与 `ci.yml`。
  - `scripts/check_vuln.sh` 增加 `govulncheck ./...` 与 `examples/ruoyi` 二进制扫描。
  - `core/bench_test.go` 在 `for b.Loop()` 每次迭代清空 `rec.Header()`（`clear(rec.Header())`），并补充经过完整 `ServeMux` 与真实中间件链的基准。
  - `ci.yml` / `bench.yml` 增加 `permissions: { contents: read }`。
- [ ] **Step 2: 执行 Stage 0 总门禁验证**
  - Run: `bash scripts/ci_local.sh && go test -bench=. -benchmem -count=6 ./core/...`
  - Expected: `LOCAL-CI PASS` 且 6 组基准样本输出正常。
- [ ] **Step 3: 提交**
  - `git commit -m "chore(ci): harden check_vuln, fix golangci v2, clear bench header reuse and untrack gocache"`

---

## Stage 1：v0.5 架构重组与减负（破坏性升级，五模块 ≤ 8,050 LOC，Ruling S1-9/S1-11/S2-6）

### Task T1.1: 拆分 Multi-Module `go.work` 工作区

**Files:**
- Create: `go.work`, `core/go.mod`, `kit/go.mod`, `testkit/go.mod`, `analyzer/go.mod`, `cmd/ggo/go.mod`, `examples/go.mod`
- Modify: `scripts/ci_local.sh`, `.github/workflows/ci.yml`

**Interfaces:**
- Produces: 独立可解析模块路径 `github.com/RunningShrimp/ggo/{core,kit,testkit,analyzer,cmd/ggo,examples}`。

- [ ] **Step 1: 创建多模块 `go.mod` 与 `go.work`**：`core/go.mod` 零 `require`；`kit/go.mod` 与 `testkit/go.mod` 仅依赖 `core`；`analyzer/go.mod` 隔离 `golang.org/x/tools`；`cmd/ggo/go.mod` 隔离 CLI 与 MCP SDK；`examples/go.mod` 隔离 `modernc.org/sqlite` 与 `golang.org/x/crypto`。
- [ ] **Step 2: 编写外部消费者隔离验证命令**
  - 在 `/tmp/ggo-ext-probe` 新建临时 module，以 `replace` 指向本地 `core/` 并运行 `go list -m all` 与 `go build`。
  - Expected: 除主模块与 `github.com/RunningShrimp/ggo/core` 外含 **0 个外部模块**。
- [ ] **Step 3: 更新 `scripts/ci_local.sh` 遍历所有模块执行构建、`vet`、`-race` 与依赖检查**。
- [ ] **Step 4: 验证全工作区通过并提交**。

### Task T1.2: 落地 `core/contract`、`core/spi` 与 `core/host` 6 阶段生命周期内核

**Files:**
- Create: `core/contract/{error.go,principal.go,auth.go}`, `core/spi/{config.go,registry.go,tx.go,limiter.go,broker.go,codec.go}`, `core/host/{host.go,transport.go,health.go}`
- Test: `core/contract/contract_test.go`, `core/host/host_test.go`

**Interfaces:**
- Produces: [规格 01](01-core-host-and-spi-spec.md) 第 2–4 节全部导出类型与函数（不可变 `contract.Error`、`kindMeta`、`ErrorSpec`、`spi.ConfigSource`/`Registry`/`Discovery`/`TxManager`/`Limiter`/`Publisher`/`Subscriber`/`TraceExtractor`/`ResponseCodec`/`ErrorCodec`、`host.Component`/`Transport`/`HealthRunner`/`Host`）。

- [ ] **Step 1: 编写 6 阶段状态机与统一探针失败测试**
  - `TestHostSixPhaseLifecycleOrder`：断言事件严格满足 `Config -> StartComponent -> Bind -> HealthOK -> ReadyTrue -> Register -> ReadyFalse -> Deregister -> DrainDelay -> DrainEntry(期间 compCtx 存活且 Worker 仍收任务) -> DrainWorker -> CancelCompCtx -> StopComponentReverse`。
  - `TestHostSecondSignalInterruptsDrainDelay` & `TestHealthRunnerSingleflightAndTimeoutLeak`。
  - `TestContractErrorImmutableAndResolveOrder`。
- [ ] **Step 2: 运行测试确认红灯** (`go test -race ./core/contract ./core/host`)。
- [ ] **Step 3: 按规格 01 实现 `core/contract`、`core/spi` 与 `core/host`**（保持精炼简洁）。
- [ ] **Step 4: 运行 `-race` 测试确认 PASS 并提交**。

### Task T1.3: 重构 `core/httpx`（安全零 `unsafe` 编译引擎、原生路由、流式/Multipart）

**Files:**
- Create: `core/httpx/{router.go,middleware.go,bind.go,validate.go,codec.go,trace.go}`
- Delete: 旧 `core/{app,binder,validator,schema,health,router,middleware,context,error,auth_scheme}.go`（`schema.go` 迁往 `T2.1` `contrib/openapi`）
- Test: `core/httpx/httpx_test.go`, `core/httpx/bench_test.go`

**Interfaces:**
- Consumes: `T1.2` 的 `core/contract`, `core/spi`, `core/host`。
- Produces: 实现 `host.Transport` (`RoleEntry`) 的 `*httpx.Server`；统一标签 `path`/`query`/`header`/`default`/`json`/`validate`；`httpx.RoutePattern(ctx)`；`httpx.Stream` 与 `multipart/form-data` 辅助；`WithDocsEnabled(false)` 默认关；`WithResponseCodec`/`WithErrorCodec`。

- [ ] **Step 1: 编写失败契约与回归测试**
  - 覆盖：统一 `path:"id"`/`query:"page"`/`header:"X-Key"`/`default:"1"` 标签、零 `unsafe` 下 `CreatedAt time.Time` 挂 `datetime` 启动失败、`[1]byte` 挂 `required` 准确、真实 `dive` 递归校验、`utf8.RuneCountInString`、`TextUnmarshaler` (`time.Duration`)、`GET /{$}` 与 `GET /v1/orders/{id}` + `POST /v1/orders/export` 共存、`Content-Type` 校验防 CSRF、安全头、尾随垃圾拒绝、`ResponseController.Flush()`、Cookie 场景与 `Raw` 读 `Principal`、默认公网 `/docs` 返回 404。
- [ ] **Step 2: 运行测试确认红灯**。
- [ ] **Step 3: 实现 `core/httpx`**（单遍 `walkFields` + 安全 `reflect.Value.FieldByIndex`，`core/` 合计 **≤ 2,800 行**，Ruling S1-9）。
- [ ] **Step 4: 验证通过 + 检查 `core/` 零 `unsafe` 与 LOC**
  - Run: `go test -race -count=1 ./core/... && ! grep -rn '"unsafe"' core/`
  - Expected: PASS 且 `core/` 零 `unsafe` 导入。
- [ ] **Step 5: 提交**。

### Task T1.4: `kit/*` 激进瘦身（`3,319 → ≤ 2,300 LOC`，Ruling S1-11）

**Files:**
- Modify/Trim: `kit/config/`, `kit/data/`, `kit/obs/`, `kit/resilience/`, `kit/auth/`, `kit/jobs/`
- Delete: `kit/config/{yaml.go,validate.go}`, `kit/auth/{jwt.go,jwks.go}`, `kit/obs/{metrics.go,trace.go}`, 各包僵尸 `options.go` 中未使用的导出 `*Config`
- Test: 各 `kit/*/*_test.go`

**Interfaces:**
- Consumes: `T1.2` 的 `core/contract`, `core/spi`, `core/host`。
- Produces: [规格 02](02-kit-contrib-and-ecosystem-spec.md) 第 1 节全部精炼 API（`config.Dynamic[T]`、`data.NewDB`+`TxManager`、`obs.NewLogger`+`AdminServer`、`resilience.NewLocalLimiter`+`CircuitBreaker`+`OutboundRoundTripper`、`auth.APIKeyVerifier`、`jobs.NewPool`），全部 Option 返回 `error`。

- [ ] **Step 1: 编写覆盖新契约的失败测试**：`config.Dynamic[T]` 非法热更保留旧值、`Redact` 递归指针/切片/map、`data.DB` 实现 `host.Component` 与 `sqltx.DBTX.PrepareContext`、`obs.NewLogger` 兼容 `slog.NewMultiHandler` 与 `TraceExtractor`、`jobs.Pool` 保留入队 `trace_id`/`request_id` 且实现 `host.Transport (RoleWorker)`、`resilience.OutboundRoundTripper` 截止时间预算。
- [ ] **Step 2: 运行测试确认红灯**。
- [ ] **Step 3: 删除 4 个残轮与 11 个僵尸 Config，完成精炼实现**。
- [ ] **Step 4: 验证 `kit/` 全量 `-race` 测试通过、无跨 `kit` 依赖且 `kit/` 非测试 Go ≤ 2,300 行（Ruling S1-11）**。
- [ ] **Step 5: 提交**。

### Task T1.5: `analyzer/` 瘦身与 `GGO001–GGO009` 全量修复（`2,632 → ≤ 1,100 LOC`）

**Files:**
- Delete: `analyzer/impact.go`, `analyzer/impact_test.go`, `analyzer/testdata/impactmod/`
- Modify: `analyzer/{analysis.go,baseline.go,config.go,rules.go,run.go}`
- Test: `analyzer/{rules_test.go,config_test.go,baseline_test.go,run_test.go}`

- [ ] **Step 1: 编写覆盖全部规则绕过/误报的失败测试**（对应 [规格 03](03-harness-security-and-eval-spec.md) 第 1 节表格：`GGO001` `contract/v2` 与 `contrib/` 隔离、`GGO002` `%w` 与 `core/` 必查、`GGO003` 全仓与 `*pgxpool.Pool`/`map`、`GGO004` 真实 `httpx.Raw`、`GGO005` `*httpx.Context`、`GGO006` `http.Get`/`Timeout:0`、`GGO007` 真实指标库且放过 OTel Span、`GGO008` 带空格 `// ggo:allow GGO008`、`GGO009` 无全局 Flag 污染）。
- [ ] **Step 2: 运行测试确认红灯**。
- [ ] **Step 3: 删除 `impact.go`，改单遍 `packages.Load` + `inspect.Analyzer` + 统一指令解析器 + `ggo.json` 配置**。
- [ ] **Step 4: 验证通过且 `analyzer/` 非测试 Go ≤ 1,100 行**。
- [ ] **Step 5: 提交**。

### Task T1.6: `testkit/` 瘦身与多认证/OpenAPI 兼容修复（`551 → ≤ 350 LOC`）

**Files:**
- Delete: `testkit/clock.go`
- Modify: `testkit/testkit.go`, `testkit/assert.go`
- Test: `testkit/testkit_test.go`

- [ ] **Step 1: 编写失败测试**：`TestTestkitWithNamedAuthSchemes`、`TestDecodeExplicitEnvelopeMode`（不盲拆 `"data"` 且保真 `int64 > 2^53`）、`TestLookupPathOverflowAndEmptySegment`、`TestFrameworkErrorNoDrift`、`TestWithRollbackTx`。
- [ ] **Step 2: 运行测试确认红灯**。
- [ ] **Step 3: 删除 `clock.go`，实现兼容修复、补齐 `t.Helper()`、`AsTenant`/`AsRoles`/`WithContext` 与 `WithRollbackTx`**。
- [ ] **Step 4: 验证通过且 `testkit/` 非测试 Go ≤ 350 行**。
- [ ] **Step 5: 提交**。

### Task T1.7: Stage 1 减半总审计与文档归档收口

- [ ] **Step 1: 运行全工作区 LOC 统计校验脚本**，核对 `core ≤ 2,800`、`kit ≤ 2,300`、`analyzer ≤ 1,100`、`cmd/ggo` 当前待 T2.4 收口（最终上限 `≤ 1,500`）、`testkit ≤ 350`，五模块合计 **≤ 8,050 行**（Ruling S1-9/S1-11/S2-6）。
- [ ] **Step 2: 归档过期文档**（将 `docs/acceptance/*` 等历史记录移入 `docs/archive/`，保留精简活文档索引）。
- [ ] **Step 3: 运行 `bash scripts/ci_local.sh` 验证全模块通过并提交**。

---

## Stage 2：v0.6 生态适配器、企业样板与 AI 正 ROI 验收

### Task T2.1: 基础 `contrib/*` 模块交付（YAML / OTel / Prom / OIDC / OpenAPI）

**Files:**
- Create: `contrib/config/yaml/`, `contrib/obs/otel/`, `contrib/obs/prom/`, `contrib/auth/oidc/`, `contrib/openapi/`（各含独立 `go.mod` 与单测）
- Modify: `go.work`

- [ ] **Step 1: 逐模块编写契约失败测试**（YAML 锚点/多行/结构体切片；OTel W3C 传播与 `OnStop` 刷出；Prom 合法语法 + `r.Method` 白名单 + Exemplar；OIDC `EdDSA`/冷却/负缓存/`OnStop` 关闭协程；OpenAPI `$ref`/分状态码 `ErrorSpec`/Envelope 一致/启动期预构建零请求期反射）。
- [ ] **Step 2: 运行测试确认红灯**。
- [ ] **Step 3: 封装对应成熟 OSS SDK 并实现 `core/spi` 与 `host.Component` 接口**。
- [ ] **Step 4: 逐模块执行 `go test -race -count=1 ./...` 与 `govulncheck ./...` 验证通过并提交**。

### Task T2.2: Java/Nacos 与微服务 `contrib/*` 模块及真实互通演练

**Files:**
- Create: `contrib/config/nacos/`, `contrib/registry/nacos/`, `contrib/transport/grpc/`, `contrib/data/pgx/`, `contrib/broker/nats/`, `contrib/resilience/redis/`（各含独立 `go.mod`）
- Create: `examples/interop-nacos-java/`（或独立演练验证脚本）
- Modify: `go.work`

- [ ] **Step 1: 编写失败测试**：配置热更/非法值保留旧值/乱序版本拒收、Spring Cloud Alibaba 元数据字段对齐、gRPC ↔ `contract.Error` 状态映射、pgx 事务/Savepoint/异池隔离、NATS Outbox/Inbox 幂等去重、Redis GCRA 限流。
- [ ] **Step 2: 实现 6 个适配器模块**。
- [ ] **Step 3: 使用 podman 启动真实 Nacos Server + Java Spring Cloud 示例消费者 + Go 服务，执行双向发现、动态配置更新/回滚、滚动摘流（记录旧实例最后请求时间戳）与 OTel 链路贯通演练**。
- [ ] **Step 4: 保存演练输出证据并提交**。

### Task T2.3: 重构 `examples/order` Clean Arch 双装配样板 + SDK Bundle + 治理 `examples/ruoyi`

**Files:**
- Restructure: `examples/internal/modules/order/{domain,app,contract,adapter/{httpx,grpcx,sqlrepo,pricing}}/`, `examples/cmd/{monolith,order-svc}/`, `examples/internal/sdk/corpdemo/`
- Modify: `examples/ruoyi/`（修复前后端契约漂移、接入 `kit/data.TxManager`、移出 `examples/ruoyi/ui/` 改为版本化拉取脚本）
- Move: 将 `examples/apimigration` 等内部回归夹具移出 `examples/`

- [ ] **Step 1: 编写 `order` 双装配等价测试矩阵**（同一组用例同时驱动 `pricing.NewLocal` 与 `pricing.NewRemote`，断言金额、租户、缺货、过期、取消、幂等键与 `domain/`+`app/` 零改动）。
- [ ] **Step 2: 实现 Clean Arch `order`、`corpdemo` `Extension/Bundle` 示范及 `ruoyi` 剩余契约修复**。
- [ ] **Step 3: 验证 `GGO001` 拦截任何 `domain`/`app` 对 `contrib/*`/SDK 的直接导入，移除 vendored UI 后跑通全量示例测试**。
- [ ] **Step 4: 提交**。

### Task T2.4: `cmd/ggo/` 生产力命令与官方 MCP 重写（`1,587 → ≤ 1,500 LOC`，Ruling S2-6）

**Files:**
- Modify/Create: `cmd/ggo/{main.go,check.go,map.go,docs.go,delta.go,baseline.go,scaffold.go,sdk.go}`, `cmd/ggo/internal/contract/snapshot.go`, `cmd/ggo/mcp/`
- Delete: 手写 `cmd/ggo/mcp/server.go`、`cmd/ggo/mcp/tools.go` 中失真的 AST `endpointInspect` 与 `projectMap`

- [ ] **Step 1: 编写失败测试**
  - `ggo new` 生成的新项目直接通过 `ggo check --mode=audit`；
  - `ggo gen module billing` 一次通过 `GGO001–GGO009`；
  - `ggo map` 不传 `--snapshot` 直接 AST 提取真实 `httpx.Get(v1, ...)` 分组路径；
  - `ggo docs` 正常处理 `/users/password` 路由；
  - `ggo delta` 识别 Envelope 删字段、`ErrorSpec` 删码与新增未鉴权路由；
  - 官方 `modelcontextprotocol/go-sdk` MCP 全工具结构化 JSON 截断与安全沙箱验证；
  - `ggo baseline prune` 清理过期基线。
- [ ] **Step 2: 实现并收敛 `cmd/ggo/` 至 ≤ 1,500 LOC（Ruling S2-6）**。
- [ ] **Step 3: 验证通过并提交**。

### Task T2.5: AI-Native 正 ROI 终验、性能基线复核与 v1.0-rc 发布清单

- [ ] **Step 1: 校准并重跑 `evals/tasks_v2.json` 配对评测**，确认同时满足 `pass_at_1(on) - pass_at_1(off) >= +0.05`、`rework_rate(on) <= rework_rate(off)`、`violation_density(on) < violation_density(off)` 与 `tokens_median(on) <= tokens_median(off) * 1.10`。
- [ ] **Step 2: 在负载稳定机器执行同机串行 AB/BA `go test -bench=. -benchmem -count=6 ./core/httpx/...` 并通过 `scripts/check_perf.py`**。
- [ ] **Step 3: 运行全工作区 `bash scripts/ci_local.sh`、`golangci-lint` v2、`govulncheck ./...` 及全部模块二进制漏洞扫描，校验框架五模块非测试 Go 总量 ≤ 8,050 行（Ruling S2-6）**。
- [ ] **Step 4: 清理 `evals/results-v2/` 大体积跟踪文件或迁入制品存储，输出 v1.0-rc 发布审批单**。

---

## 逐阶段 LOC 追踪总表（框架非测试 Go）

经 Stage 1/2 裁决（Ruling S1-9 / S1-10 / S1-11 / S2-6）如实同步：删除旧轮子（YAML/JWT/JWKS/Metrics/Trace/impact/clock/unsafe binder）的同时，诚实计入了 v0.5/v0.6 净增的微服务生命周期内核、韧性能力与 CLI/MCP 生产力命令（`core/host` 6 阶段、`core/spi`、`config.Dynamic[T]`、分片限流、熔断器、`OutboundRoundTripper`、`jobs.Pool`、`cmd/ggo` AST/Types `map`、递归 `delta`、`new`/`gen`/`sdk` 脚手架与官方 MCP Go SDK 重写）。另移出 `examples/ruoyi/ui`（−28,428 行）与 `evals/results-v2`（−260 个跟踪文件）。

| 里程碑 / 任务 | `core/` | `kit/` | `analyzer/` | `cmd/ggo/` | `testkit/` | **Stage 1 四模块** | **五模块合计** | 目标进度 |
|---|---:|---:|---:|---:|---:|---:|---:|---|
| 基线（v0.4 候选，`4469feb`） | 3,074 | 3,319 | 2,632 | 1,587 | 551 | 9,576 | **11,163** | 0% |
| Stage 0 完成（`9ac4ce7`） | 3,223 | 3,639 | 2,626 | 1,690 | 551 | 10,039 | **11,729** | 止血优先 |
| 最终硬上限（S1-9/10/11/S2-6） | **≤2,800** | **≤2,300** | **≤1,100** | **≤1,500** | **≤350** | **≤6,550** | **≤8,050** | −27.9% vs v0.4 / −31.4% vs S0 |
| Stage 1 实测（`T1.7`） | **2,762** | **2,244** | **1,099** | 1,693 *(待 T2.4)* | **350** | **6,455** | 8,148 *(待 T2.4)* | 四模块 −32.6% |
| **v0.6-rc 实测（`T2.5`）** | **2,774** | **2,298** | **1,097** | **1,450** | **350** | **6,519** | **7,969** | **−28.6% vs v0.4 / −32.1% vs S0** |
