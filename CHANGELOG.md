# Changelog

本文件记录面向用户的可见变更。版本遵循[决策 1 兼容策略](docs/archive/pre-v0.5-planning/roadmap-2027.md)：补丁版本保持兼容；破坏性变更仅进次版本，并提前声明弃用与迁移说明。

## v1.8.0 (2027-01-02)

- **工作区收敛（24 → 9 模块）**：收敛为 `core`、`kit`（含下沉的零第三方依赖 `kit/openapi`）、`analyzer`、`cmd/ggo`、`testkit`、`contrib`、`contrib/obs`（共享 `obshttp` 状态记录与方法归一化）、`contrib/nacos`（共享 singleflight `nacosx` 并隔离 Nacos 传递依赖图）与单一 `examples` 模块（合并 `interop-nacos-java`、`recipes` 与迁移后的 `examples/cmd/loadgen`）；移除根目录 `go.mod` 与 `go.sum`。
- **精简与退场**：移除 `contrib/resilience/sentinel`、`ggo dev` / `ggo.dev.yaml`（改为仓库根 `compose.yaml` [Aspire 9.5] + `Makefile` `dev-up`/`dev-down`）、未消费的 `core/spi` 孤儿类型（`Idempotency*`、`FlagEvaluator`/`EvalContext`）及 `host.FuncComponent*`/`WithWorkerHealth`。
- **`core/httpx` 受控偏移绑定与热路径优化**：在单文件 `core/httpx/bind.go` 引入启动期尺寸校验的 `reflect.StructField.Offset` 计划（13 处 `// ggo:allow GGO009`，`core/` 其余全部文件与测试为零 `"unsafe"`），新增 `FuzzBindAndValidate`（覆盖 `ValidatorCtx`、定长数组 `dive` 与双指针字段），恢复 JSON 端点类型化 `*Req` `sync.Pool` 并收紧非 JSON 分支作用域（`BenchmarkBindValidatePOST` `28 allocs/op, 2042–2043 B/op`）；补齐 0 字节 JSON CSRF 校验、`WriteSSE` deadline 清除与 `authGate` `499`/`SERVICE_UNAVAILABLE` 语义。
- **全仓安全、并发、观测与治理加固**：覆盖 `core`、`kit`（`obs` 脱敏、`admin` loopback 守卫、`config`、`client`、`resilience`、`data`/`sqltx`、`outbox` fencing + `PostgresSchema` + `PurgePublished`、`jobs`）、`contrib`（`oidc` 强制 `iss`/`aud`/`sub` + SSRF CGNAT 守卫 + 故障期 `503` 稳定、`grpc`/`connect`、`pgx`、`kafka`、`nats`、`redis`、`etcd`、`yaml`）、`contrib/obs`（`Flush()` 预写回落 `200`）、`contrib/nacos`（`nacosx` singleflight 取消回收与 panic 隔离）、`analyzer`（`GGO004`/`007`/`008`/`009`/`010`/`013`，其中 `GGO009` 绑定包路径 `hotPkg+"/httpx"` + `bind.go`）、`cmd/ggo`（`os.OpenRoot`、MCP loopback 端口阻断）及 `examples/ruoyi`（`changeUserStatus`/`resetUserPwd`/`cancelAuthUser*`/`changeRoleStatus`/`roleDataScope` 事务内管理员保护与 `bcrypt` 事务外哈希、软删除守卫）。
- **宪法修订案 A-6 与格式门禁**：SLOC 上限更新为 `core: 4,250`、`kit: 6,200`、`analyzer: 3,050`、`cmd/ggo: 3,200`、`testkit: 2,050`（五模块合计 `18,750`，`contrib <= 8,300`）；全仓非测试 Go 文件 `> 120` 字符行清零；`NOTICE.md` 精确对齐 9 模块全部 30 个第三方直接依赖。

### 破坏性变更与迁移说明（`v1.7.0 → v1.8.0`）

- **`contrib/openapi` → `kit/openapi`**：改由 `github.com/RunningShrimp/ggo/kit/openapi` 导入（零第三方依赖）。
- **`contrib/{config,registry}/nacos` → `contrib/nacos/{config,registry}`**：模块路径合并为 `github.com/RunningShrimp/ggo/contrib/nacos`。
- **`contrib` 与 `contrib/obs` 模块合并**：`auth/oidc`、`broker/{kafka,nats}`、`config/yaml`、`data/pgx`、`registry/etcd`、`resilience/redis`、`transport/{connect,grpc}` 归入 `module github.com/RunningShrimp/ggo/contrib`；`obs/{otel,prom}` 归入 `module github.com/RunningShrimp/ggo/contrib/obs`。
- **移除与替代**：删除 `contrib/resilience/sentinel`（改用 `kit/resilience.NewLocalLimiter` 或 `contrib/resilience/redis`）；删除 `ggo dev` / `ggo.dev.yaml`（改用 `make dev-up` / `make dev-down`）；移除孤儿 `core/spi` `Idempotency*`、`FlagEvaluator`/`EvalContext` 与 `core/host` `FuncComponent*`/`WithWorkerHealth`。

## v1.7.0 (2026-12-29)

- **实机集成演练全绿（Wave 7）**：9/9 rootless Podman 实机集成演练通过；`contrib/broker/nats` JetStream 投毒测试对齐 `maxDeliver=5`；`scripts/drill_b5_alerts.sh` 的 admin 监听地址绑定至 `127.0.0.1` 并支持端口环境变量覆盖。
- **Eval 与发布校验对齐（Wave 6）**：`evals/` 对齐 19 道任务与 6 工具 `ggo mcp`（`evals/paired.py:59-60` 任务数校验更新为 `21 -> 19`）；`scripts/verify_release.sh` 在模块标签校验中跳过内部 `examples` / `examples/*`（仍全量核对全部 `$MOD_DIRS` 的 `NOTICE.md` 第三方依赖）。
- **`core/spi` 纯净化与契约加固（Wave 5）**：`ResponseCodec`、`ErrorCodec`、`NewJSONErrorCodec` 自 `core/spi` 迁至 `core/httpx`；`sql.IsolationLevel` 替换为纯标准库 `spi.IsolationLevel`（`IsolationDefault`..`IsolationLinearizable`）；`spi.IdempotencyStore` 引入 fencing `claimToken`（`Begin` 返回 `(rec, claimToken, claimed, err)`，`Complete`/`Release` 接收 `claimToken`）与 `spi.ErrIdempotencyStaleToken`；`spi.Lease` 新增 `Lost() <-chan struct{}`。
- **`core/httpx` 单遍流式解码与混用标签校验（Wave 5）**：混用 `path:`/`query:`/`header:` 与 JSON body 的请求结构体须在 `Build()` 期显式标注 `json:"-"`，移除双重 JSON 解码并改为单遍流式 `json.Decode`（`DisallowUnknownFields`）；基准实测 `StaticGET` `16 allocs/op, 1291 B/op`、`BindValidatePOST` `28 allocs/op, 2043 B/op`、`MiddlewareChain` `7 allocs/op, 641 B/op`。
- **生产零 `// ggo:allow`（Wave 5）**：删除 `contrib/obs/prom/prom.go` 的 `// ggo:allow GGO007`，`analyzer` `GGO007` Case C 识别有界 map 基数上限保护（`boundRoute`），全仓生产代码现为 **0** 处 `// ggo:allow`（仅保留测试桩 `kit/data/data_test.go:31`）。当前五模块 SLOC 实测：`core: 3862/4000`、`kit: 4686/5000`、`analyzer: 3100/3100`、`cmd/ggo: 3411/3700`、`testkit: 2174/2400`（合计 `17233/18200`）。

- **工作区收敛（31 → 24 模块）**：移除 7 个低杠杆或重复模块（`contrib/ai`、`contrib/mcp`、`contrib/defaults`、`contrib/config/k8s`、`contrib/config/koanf`、`contrib/flags/openfeature`、`contrib/broker/watermill`）与 `kit/defaults`；保留 15 个高杠杆 `contrib/*` 适配器（详见 [contrib/CATALOG.md](contrib/CATALOG.md)），原子卷监听并入 `contrib/config/yaml.NewK8sSource`。
- **宪法修订案 A-5（SLOC 口径锁定）**：为消除 A-4 物理行上限诱发的 Goodhart 压行（480 行超 120 字符、71% 导出符号缺 GoDoc），切换为非空非注释 SLOC 口径并锁定上限：`core: 4,000`、`kit: 5,000`、`analyzer: 3,100`、`cmd/ggo: 3,700`、`testkit: 2,400`（五模块合计 `18,200`）。
- **契约测试与工具收敛**：`testkit/spitest` 新增 `TestLocker` 与 `TestAuthenticator` TCK；`cmd/ggo mcp` 收敛至 6 个高信号工具（`ggo_smoke_call` 不再携带 `spans`/`ggo_trace_inspect`）；`contrib/CATALOG.md` 与 `NOTICE.md` 对齐 24 模块与 31 个第三方直接依赖。
- **CI、脚本、Linter 与 Eval 加固**：`.github/workflows/bench.yml` 改为同机 `git archive` 基线对比且 fail-closed；`scripts/verify_release.sh` 启用 `set -euo pipefail`、检查全部工作区模块标签、强制 `GOWORK=off` 并在 Python 解析失败时 fail-closed；`scripts/ruoyi-dev.sh` 改用 `mktemp` 私有运行目录、检查 `:8080` 占用并对齐 `.cache/ruoyi-ui/ruoyi-ui`；`scripts/check_vuln.sh` 增扫 `monolith` 与 `order-svc`；`scripts/ci_local.sh` 打印未格式化文件并将 `unsafe` 检查扩展至测试导入；`scripts/loadgen/main.go` 改用 `wg.Go` + `recover()` 满足 `GGO013`；`.golangci.yml` 启用 `bodyclose`、`rowserrcheck`、`sqlclosecheck`、`errorlint`、`nilerr`；`evals/runner.py` 叠加 `os.environ` 覆盖 `.env` 并显式输出 `"cap"`/`"timeout"`/`"steps"`；`evals/probe.py` 保持 MCP `stderr=subprocess.PIPE`；`evals/tasks_v3.json` 为 `T01`–`T10b` 补齐 `-count=1`。
- **Eval v3 诚实披露（[evals/baseline-v3.md](evals/baseline-v3.md)）**：`DeepSeek-Flash` 105 对样本中 `pass_at_1`（`1.0` vs `1.0`，McNemar `p=1`）与 `rework_rate`（`0.0` vs `0.0`，McNemar `p=1`）均已饱和，因此综合判定为 **`ROI: FAIL`**；`tokens_median` 降低（`18,559` vs `23,296`，PASS，Wilcoxon `p=2.275e-7`），`violations_per_task` 为 `0.0` vs `0.019`（95% CI `[-0.0571, 0.0000]`，PASS），`violation_density` 为 `0.0` vs `0.6223`（win，`p=0.2008`）。

### 破坏性变更与迁移说明（`v1.6.0 → v1.7.0`）

- **`core/spi` HTTP 编解码迁至 `core/httpx`**：`ResponseCodec`、`ErrorCodec`、`NewJSONErrorCodec` 改由 `github.com/RunningShrimp/ggo/core/httpx` 导入。
- **隔离级别类型变更**：`sql.IsolationLevel` 替换为 `spi.IsolationLevel`（`IsolationDefault`..`IsolationLinearizable`），需同步更新事务选项引用。
- **`spi.IdempotencyStore` fencing 令牌**：`Begin` 返回 `(rec, claimToken, claimed, err)`，`Complete` / `Release` 须传入 `claimToken`；陈旧令牌返回 `spi.ErrIdempotencyStaleToken`。
- **`spi.Lease` 新增方法**：新增 `Lost() <-chan struct{}`，所有自定义 `spi.Lease` 实现须补齐该方法。
- **`core/httpx` 混用结构体标签要求**：同时包含 `path:`/`query:`/`header:` 与 JSON body 的请求结构体须为非 body 字段显式标注 `json:"-"`，否则 `Build()` 报错。
- **模块裁剪**：移除 `contrib/ai`、`contrib/mcp`、`contrib/defaults`、`contrib/config/k8s`、`contrib/config/koanf`、`contrib/flags/openfeature`、`contrib/broker/watermill` 与 `kit/defaults`；Kubernetes 原子卷监听改用 `contrib/config/yaml.NewK8sSource`。

## v1.6.0 (2026-12-28)

基于 [v1.6.0 对抗性深度审查报告](docs/architecture-review-v1.6.0.md) 的多波次加固与 31 模块生态演进汇总（注：模块清单与 SLOC 口径已在上述 v1.7.0 中更新为 24 模块与 A-5 SLOC）：

- **31 模块 `go.work` 工作区与适配器矩阵（历史状态）**：当时扩展至 31 个独立模块（含 22 个 `contrib/*` 适配器与 9 个 `kit/*` 标准件），覆盖 ConnectRPC、gRPC、Kafka、NATS JetStream、Watermill、etcd、Nacos、k8s、koanf、Redis `Limiter`/`Locker`、Sentinel、OpenFeature、pgx、OIDC、OTel、Prometheus、OpenAPI、运行时 MCP/A2A 与 `contrib/ai`。
- **宪法修订案 A-4（历史状态）**：重校五个预算模块非测试 Go 物理行上限为 `core: 3,800`、`kit: 4,500`、`analyzer: 1,950`、`cmd/ggo: 4,000`、`testkit: 1,150`（合计 `15,400`），保持 P1–P9、零第三方运行时依赖与零 `unsafe` 边界不变。
- **静态分析与 CLI/MCP 升级**：`analyzer` 扩展至 `GGO001`–`GGO014`（覆盖跨传输鉴权、事务内出站调用、双写、协程逃逸与高基数指标），`cmd/ggo` 新增 `ggo dev`、`ggo add`、`ggo gen adapter`、`--workspace`、`--otel-weaver` / `--weaver-check` 与运行时诊断工具。
- **安全与可靠性加固**：修复跨租户 Baggage 注入、多协议幂等元数据绕过、分析器规则漏检、供应链 `GOWORK=off` 独立模块扫描、核心生命周期/SSE/TLS/绑定安全、`testkit/spitest` 契约校验严格度、`evals/runner.py` 沙箱与中止保护，以及示例项目部门树查询、IPv6 解析、密钥 fail-closed 与健康门控。
- **Eval v3 基准**：新增 `evals/tasks_v3.json`、Darwin `sandbox-exec` 隔离执行器（`evals/isolation.py`）、探针桥（`evals/probe.py`）与配对统计报告 [evals/baseline-v3.md](evals/baseline-v3.md)（`pass_at_1` 饱和，`ROI: FAIL`，见上方披露）。

## v0.6.0-rc.2 (2026-12-27)

预发布版本（保留远端 `v0.6.0-rc` 标签不动）。详见[架构审查与迁移说明](docs/archive/architecture-review-v0.4.md)与 [v0.5 审查记录](docs/archive/architecture-review-v0.5.md)。

- **破坏性架构重组（Multi-Module `go.work` & 微内核减重）**：工作区拆分为 19 个 Go 模块（根模块、`core/`、`kit/`、`testkit/`、`analyzer/`、`cmd/ggo/`、11 个 `contrib/*`、2 个 `examples/*`）。`core/` 拆分为 `spi`、`errors`、`httpx`、`host` 四层，保持零第三方运行时依赖与零 `unsafe`；5 个核心模块非测试代码收口至 `7,985 / 8,050` 行（`core=2,800`、`kit=2,298`、`analyzer=1,087`、`testkit=350`、`cmd/ggo=1,450`）。
- **核心生命周期与运行时硬化**：
  - 每个 App 在 `NewApp` 内只构建一次全局中间件，依赖 `OnStart` 的资源须在处理请求时读取；单校验器拒绝有类型的 nil 与冲突策略；跨选项重名模块、重复启动已启动模块会报错；仅有关闭钩子的模块也会逆序清理。
  - `TxManager` 拒绝跨连接池嵌套事务；外部事务可用 `sqltx.WithTx(ctx, db, tx)` 标记归属；其他池上的直接操作独立提交。
  - 工作池取消后拒绝入队并排空已接收任务；熔断器忽略旧轮次迟到结果（`IsFailure` 需支持并发）；Retry 尊重预取消与退避上限。
  - 接线 `host.WithConfigHandler`（Phase 1 `Load` 与 `Watch` 纳入 `serveWG` 生命周期管理）。
- **11 个 `contrib/*` 生态插件与 Clean Arch 双形态装配**：新增 `contrib/auth/oidc`、`contrib/broker/nats`、`contrib/config/nacos`、`contrib/config/yaml`、`contrib/data/pgx`、`contrib/obs/otel`、`contrib/obs/prom`、`contrib/openapi`、`contrib/registry/nacos`、`contrib/resilience/redis`、`contrib/transport/grpc`。`examples/cmd/monolith` 与 `examples/cmd/order-svc` 演示同一订单领域核心的单体/微服务双形态装配（含 `OutboxRelay` 与 Nacos/NATS/Prom/OpenAPI/YAML 接线）；新增 `examples/interop-nacos-java` 互操作示例；订单示例按租户划分访问范围；RuoYi 前端改为 `scripts/fetch-ruoyi-ui.sh` 按需拉取。
- **官方 MCP SDK 与 Harness 升级**：`cmd/ggo` 切换至官方 `github.com/modelcontextprotocol/go-sdk`；CLI 和 MCP 统一处理不确定的认证声明，修复应用模块路径与输出截断漏报；升级 `GGO001–GGO009` 静态门禁与多模块 `scripts/ci_local.sh`。清理全仓孤岛/死代码（`spi.FormatTOML`、`host.EndpointAddr.Metadata`、`analyzer.Report.Marshal`、`nacosWatcher.{group,namespace}`、退役脚本与旧版 v1 评测资产），补齐 `core/`、`kit/`、`testkit/`、`contrib/*` 与订单模块零覆盖公共 API 单测。
- **v2 评测基线（`GLM-5.3-flash`，130 样本，`--thinking off`，0 错误）**：`pass_at_1` `0.8923` vs `0.8154`（+7.69pp）、`rework_rate` `0.1231` vs `0.2154`（-42.9%）、`tokens_median` `83,090` vs `95,389`（-12.9%）、`violation_density` `0.3246` vs `0.3212`（1 vs 1 持平，REQ-SEC-014 3/4 达标）。
- **发版说明与已知限制**：
  - 本版为 Prerelease；根标签 `v0.6.0-rc.2` 与 16 个子模块标签（`core/`、`kit/`、`testkit/`、`analyzer/`、`cmd/ggo/` 及 11 个 `contrib/*`）已同步发布，内部 `require` 已对齐至 `v0.6.0-rc.2`。
  - 外部 `go get github.com/RunningShrimp/ggo/core@v0.6.0-rc.2` 可直接消费；`kit/`、`testkit/`、`cmd/ggo/`、`contrib/*` 因保留本地 `replace` 指向仓库内相对路径，外部直接安装需使用 `replace` 或源码构建。
  - GitHub Actions 计费锁期间以 `bash scripts/ci_local.sh`（19/19 模块）为权威本地门禁。

## v0.4.0 (2026-12-17)

- 新增 `core.WithAuthScheme` 和 `core.UseAuthScheme`，一个 App 可以为不同端点分别绑定身份校验器和 OpenAPI 安全方案。支持 `apiKey` 与 `http`。
- 泛型路由及 Raw 路由在注册时选择方案。命名模式下，漏选、重复选择、未知方案或策略冲突均在启动时报告。认证失败不会尝试其他校验器。
- 旧的单校验器接口保持兼容。启用命名模式时须一起迁移该 App 的受保护路由。用法见[认证方案示例](docs/core-api-spec.md#多种凭证共用一个-app)。

## v0.3.0 (2026-12-15)

- **analyzer**：新增 GGO008（V-1：导出且返回 `error` 的 `New*` 构造器必须使用 functional options，允许前导 `context.Context`）与 GGO009（V-2：`core/` 请求热路径与运行时闭包禁止 `reflect` API 调用，启动期计划编译放行，登记残余用 `ggo:allow GGO009` 行注释）。已修复 `core/validator.go` required 默认分支热路径闭包调用 `ft.Kind()` 的反射残留；`examples/ruoyi.NewStore`/`NewAuthService` 迁移为 functional options。

## v0.2.0 (2026-12-14)

- **破坏性变更**：模块路径由 `github.com/ggo-framework/ggo` 改为 `github.com/RunningShrimp/ggo`，与公开仓库对齐（D-R3-02）。所有导入路径需同步替换；公开标签 v0.1.0 早于本次变更，模块安装从本版本生效。历史验收证据与评测样本保留旧路径，作为当时运行的记录。
- **本地 CI**：新增 `scripts/ci_local.sh`，一次执行五条硬门禁、三条依赖边界与供应链扫描；`.github/workflows/ci.yml` 复用同一脚本。GitHub Actions 因账户计费锁不可用，本地 CI 为当前权威入口（D-R3-03）。

## v0.1.0 (2026-12-14)

首个版本（本地预演标签；对外发布与公开模块安装另待授权，见 docs/agent-queue.md X-01/X-PUB）。

- **core 微内核**：app 生命周期、路由（显式鉴权策略）、请求绑定与编译期校验计划、统一错误体系、有界上下文与连接池、中间件链（Recover/RequestID/MaxBody/AccessLog/Auth Gate）、健康探针、OTel 追踪导出。运行时零第三方依赖（Go 1.24+ 标准库）。
- **kit 企业套件**：config、obs、resilience（限流/重试/熔断/超时）、auth（JWT 验证器与权限）、data（database/sql 事务六行为）、jobs（任务队列，OnStop 排空缓冲）。仅依赖 core 与标准库。
- **analyzer**：GGO001–GGO007 七条静态规则；GGO003 覆盖模块内 `_test.go`，行注释 `ggo:allow` 豁免留痕。
- **cmd/ggo**：`check --mode=diff|audit` 门禁、契约快照、端点检查、项目地图、行为验证、`mcp` stdio 服务（五工具）。
- **testkit** 与示例：examples/order（教学）、examples/orderkit（生产级全链路）、examples/ruoyi（八子系统 E2E，含官方前端对接）。
- **evals**：十题任务集、runner（Anthropic/OpenAI 兼容双通道）、summarizer 与六维基线（evals/baseline.md）。
- **独立验收**：13 份验收报告与证据落盘 docs/acceptance/（四问终裁 A=PASS；B 项 D-SEC-01 已于 Go 1.27.5 复扫归零，D-SEC-02 待修复）。
- **性能**：干净窗口基准 StaticRoute 175.3 ns/3 allocs、BindRoute 597.8 ns/11、MiddlewareChain 1928.5 ns/18，预算 6/6 达标（evidence/stage4-bench.txt）。
