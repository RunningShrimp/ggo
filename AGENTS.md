# gGo Framework — Agent Entrypoint

> 2026-12-13 经人工裁决采用本形态（`docs/project/INSTANCE.md` 冲突记录 C-1），替换原有的导航式入口；原件见提交 `6c0bd96`。

## 命令区（Commands；就近优先：本会话新鲜输出 > 同一提交上的 CI > 文档）

工作区已拆分为 Multi-Module `go.work`（共 24 个模块：`.`、`./analyzer`、`./cmd/ggo`、`./contrib/auth/oidc`、`./contrib/broker/kafka`、`./contrib/broker/nats`、`./contrib/config/nacos`、`./contrib/config/yaml`、`./contrib/data/pgx`、`./contrib/obs/otel`、`./contrib/obs/prom`、`./contrib/openapi`、`./contrib/registry/etcd`、`./contrib/registry/nacos`、`./contrib/resilience/redis`、`./contrib/resilience/sentinel`、`./contrib/transport/connect`、`./contrib/transport/grpc`、`./core`、`./examples`、`./examples/interop-nacos-java`、`./examples/recipes`、`./kit`、`./testkit`），涉及跨模块检查优先使用 `bash scripts/ci_local.sh` 或 `make` 目标：

- 构建：`make build`（遍历全部 `go.work` 模块，单模块如 `cd core && go build ./...`）
- 测试：`make test-race`（遍历全部模块执行 `go test -race -count=1 -cover ./...`）
- Lint：`make vet` 与 `make lint`（`golangci-lint` v2）
- 格式：`test -z "$(gofmt -l . | grep -v -e testdata -e '.gomodcache')"`
- 静态分析门禁：`make audit`（构建 `cmd/ggo` 后逐模块执行 `ggo check --mode=audit --format=json --root <mod>`）
- 供应链门禁：`bash scripts/check_vuln.sh`（逐模块 `govulncheck` + 候选二进制扫描）
- 基准（改动 `core/httpx/` 热路径时）：`cd core && go test -bench=. -benchmem -count=6 ./httpx/...`

以上测试、Lint、格式、静态分析、供应链五条是 CI 的硬门禁（`.github/workflows/ci.yml` 的 gate 步骤），任何一条失败即视为未完成，不得报告通过；构建命令 CI 不单独执行，vet 与 test 会编译全部包。`ggo check --mode=diff --format=json` 是内环秒级检查（见 `docs/harness-and-boundaries.md`），不能代替硬门禁；`make check` 只含 build、vet、test-race，不含格式检查、audit 与供应链扫描。

本地 CI 入口：`bash scripts/ci_local.sh`（一次执行上述五条、三条依赖边界与供应链扫描；GitHub Actions 计费锁期间以该脚本输出为准，容器演练统一用 podman）。

## 项目概览（Source of Truth）

本文件是人类与编码代理的唯一入口。深入规格放 `docs/`，机械规则放 `analyzer/`。

**每一行代码都是负担。** 先尝试删除、复用标准库或组合已有能力。新增抽象要说明它消除了哪项重复决策，用行为测试守住契约。详见 [架构原则](docs/architecture.md#31-极简风格与可读性)。

1. Architecture & ADRs: `docs/architecture.md`. Core & Kit API spec: `docs/core-api-spec.md`.
2. Harness, Analyzer & CLI/MCP: `docs/harness-and-boundaries.md`. Design specs: `docs/design/` (`01-core-internals.md` to `04-security-concurrency-perf.md`).
3. Roadmap & DoD: `docs/roadmap.md` & `docs/roadmap-v1-to-v2.md`. Mechanical rules: `analyzer/rules.go` (GGO001 to GGO014).
4. Dependency direction is one-way: `core/` (stdlib only), then `kit/*`, then business code. `testkit/`, `analyzer/` and `cmd/ggo/` are harness and stay beside that chain, never inside it.

## When 修改 `core/`、`kit/`、示例或业务模块（Repository Boundaries）

- `core/` MUST have zero third-party runtime dependencies (Go 1.26+ stdlib only). 多模块工作区统一经 `bash scripts/ci_local.sh` 校验（含 `GOWORK=off go list -C core -m all` 与逐家族依赖边界）。验证：`test -z "$(comm -23 <(go list -deps ./core/... | sort) <(go list std | sort) | grep -vE '^github.com/RunningShrimp/ggo/core(/|$)')"`
- `kit/*` packages may depend only on `core/` and stdlib. 同一 kit 的子包可复用，跨 kit 依赖由 `bash scripts/ci_local.sh` 逐目录检查（完整 24 模块校验同走 `bash scripts/ci_local.sh`）。验证：`test -z "$(comm -23 <(go list -deps ./kit/... | sort) <(go list std | sort) | grep -vE '^github.com/RunningShrimp/ggo/(core|kit)(/|$)')"`
- `testkit/`, `analyzer/`, and `cmd/ggo/` MUST NOT leak into `core/` runtime paths. 验证：`test -z "$(go list -deps ./core/... | grep -E '^github.com/RunningShrimp/ggo/(testkit|analyzer|cmd)(/|$)')"`
- Every HTTP endpoint MUST declare an explicit auth policy (`Public`, `RequireAuth`, or `RequirePerm`). 验证：`make audit`（analyzer 规则 GGO004，识别 Get、Post、Put、Patch、Delete、Raw、Mount 注册调用）
- Follow the Single Handling Rule for errors: either wrap and return (`%w`), or log once at the boundary — never both. 验证：`make audit`（analyzer 规则 GGO002）
- Goroutines MUST use supervised `WaitGroup.Go`/`errgroup.Group.Go` with `recover()` and MUST NOT capture `http.ResponseWriter`/`*http.Request`. 验证：`make audit`（analyzer 规则 GGO013）；SLOC 硬预算见 `docs/sdd/constitution.md` 修订案 A-5（`python3 scripts/check_loc.py`）。

前两条的验证命令刻意不用 Go 模板语法（双花括号）：SuperProject 的占位符检查会把双花括号当成未填实的占位符。改写它们时请保持这一点。

## 验证缺口登记表（规则原文保留，裁决状态与机械校验如下）

| 编号 | 规则（替换前 `AGENTS.md` 的原文） | 为什么现在没有验证命令 | 待裁决选项 |
|---|---|---|---|
| V-1 | All constructors with validation MUST use functional options returning `error`. | 无 analyzer 规则；文本检查无法判定语义 | **已裁决（2026-12-15 用户裁决）**：新增 analyzer 规则 GGO008（非测试文件中导出的返回 `error` 的 `New*` 构造器必须为“可选前导 `context.Context` + `opts ...Option`”函数选项形态；把“带校验”机械限定为返回 `error` 的导出 `New*`，无 `error` 结果的构造器不在规则范围；行注释 `ggo:allow GGO008` 豁免）。验证命令同 GGO002/GGO004。 |
| V-2 | Keep hot paths reflection-free; compile binding/validation plans at startup only. | `core/httpx/` 启动期编译绑定与校验计划，热路径仅执行编译后的闭包 | **已裁决（2026-12-15 用户裁决；v0.5/v0.6 更新）**：analyzer 规则 GGO009 扫描 `core/` 非测试文件（`core/httpx/` 已达成零 `unsafe`，旧 `core/validator.go` Map `reflect.NewAt` 残余已随重组移除；当前 `core/` 热路径约束由 `GGO009` 守卫，豁免统一使用行注释 `// ggo:allow GGO009 [reason]`）。验证命令同 GGO002/GGO004。 |
| V-3 | Never use `func init()` or mutable package-level globals for dependencies. | 朴素的 grep 检查会误报测试桩（如 SQL 桩驱动注册） | **已裁决（2026-12-13 用户裁决；v0.5/v0.6 更新）**：GGO003 通过单遍 `Tests:true` 加载覆盖全仓库生产代码与 `_test.go`（prod+test 作用域）；测试桩合法例外统一使用行注释 `// ggo:allow GGO003 [reason]` 豁免并留痕。验证命令与 GGO002/GGO004 相同：`make audit` |

## 标准工作流（Standard Workflow）

1. **Reproduce**: Read the relevant spec in `docs/` and write or locate a failing test first.
2. **Locate**: Inspect the target package and contract boundaries before editing; avoid broad blind scans.
3. **Modify**: Make minimal, idiomatic Go changes matching `docs/core-api-spec.md`.
4. **Verify**: Run the full local gate on the final tree before finishing; never claim pass without fresh command output. That means the first five commands in 命令区 on every change, and the benchmark command when touching `core/` hot paths.

## RuoYi 演示运行手册（命令与环境陷阱，属操作知识，不是规则）

- Run: `cd examples/ruoyi && go run . --demo -addr :8080` (`/readyz` probe; D-SEC-02 后密钥缺省 fail-closed，`--demo` 才用内置演示密钥，生产用 `--jwt-secret`/`RUOYI_JWT_SECRET`), or `bash scripts/ruoyi-dev.sh` for one-command start/stop with pidfile and port-occupancy handling. Long-running processes must use nohup + pidfile: AI-session-spawned foreground servers get reaped when the session ends.
- Response contract (intentional deviation from upstream RuoYi): real HTTP status codes carry error classes (401/403/404/409/422); the success body is `{code,msg[,rows,total,data]}` with `code=200`. Upstream RuoYi returns HTTP 200 + `code:500` for errors.
- Test environment: SQLite via the modernc driver, WAL mode, `_pragma` DSN (see `examples/ruoyi/db.go` `openDB`, incl. busy_timeout notes).
- Port check before start: `lsof -iTCP:8080 -sTCP:LISTEN`. A stale IPv4 listener makes a new process silently bind IPv6-only while requests still hit the old binary.
- Cache trap: when default Go caches are unwritable, `export GOCACHE="$PWD/.gocache" GOMODCACHE="$PWD/.gomodcache" GOSUMDB=off`.
- E2E reference tests: `examples/ruoyi/ruoyi_test.go`, `examples/ruoyi/frontend_test.go`; probe via `curl http://127.0.0.1:1024/dev-api/...` proxy.
- AI-friendliness evidence: `docs/ai-friendly-deep-test.md`.

## 适用技能（Applicable Skills）

Go Core: `golang-design-patterns`, `golang-project-layout`, `golang-error-handling`, `golang-concurrency`, `golang-performance`, `golang-observability`, `golang-security`, `golang-context`, `golang-safety`, `golang-database`, `golang-cli`, `golang-testing`.
Harness & MCP: `eval-harness`, `go-mcp-server-generator`.

## 背诵测试（开工前复述）

不看文件，逐条复述：命令区 7 条命令、When 章节 5 条规则及各自的验证命令、验证缺口登记表 3 项裁决内容与验证命令（V-1/GGO008、V-2/GGO009、V-3/GGO003 扩展）。任何一条复述不出，先重读本文件再动手。
