# Changelog

本文件记录面向用户的可见变更。版本遵循[决策 1 兼容策略](docs/roadmap-2027.md)：补丁版本保持兼容；破坏性变更仅进次版本，并提前声明弃用与迁移说明。

## 未发布

详见[审查与迁移说明](docs/architecture-review-v0.4.md)。以下行为变化应在次版本发布前核对。

- 每个 App 在 NewApp 内只构建一次全局中间件，依赖 OnStart 的资源须在处理请求时读取。单校验器拒绝有类型的 nil 与冲突策略。跨选项重名模块、重复启动已启动模块会报错。仅有关闭钩子的模块也会逆序清理。
- `TxManager` 拒绝跨连接池嵌套事务。外部事务可用 `sqltx.WithTx(ctx, db, tx)` 标记归属。其他池上的直接操作独立提交。
- 工作池取消后拒绝入队，排空已接收的任务。熔断器忽略旧轮次的迟到结果，`IsFailure` 需支持并发。Retry 尊重预取消与退避上限。
- CLI 和 MCP 统一处理不确定的认证声明，审计修复应用模块路径和输出截断漏报。订单示例按租户划分访问范围。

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
