# 01 · 环境与验收基线（阶段 0）

- 冻结时间：2026-12-14 00:36 +08:00（独立验收会话，与开发队列同工作区）
- 原始输出：`evidence/stage0-env.txt`；逐文件清单：`evidence/stage0-manifest.txt`

## 候选版本

| 项 | 值 |
|---|---|
| 分支 | superproject-init |
| HEAD | 6c0bd9622bd5bf365a05494d887c37a1d1e59d8a（提交 2026-12-13 前基线；**候选=HEAD+工作树**） |
| 工作树 | 43 个已修改文件（+1446/−366）+ 67 个未跟踪文件，暂存区空 |
| 标签 | 0 个（`git tag` 空 → 外部可安装验收无候选发布物，见 09） |
| 远端 | 无（无推送/发布面） |
| 源码清单 SHA-256 | `6f20c08bc4675b91ad8d736a36413ae740130830178e726102968242164bf770`（542 文件聚合，排除 .env/.mimosa/.v2c/AGENTS.md.suggested.md） |

## 工具链与环境

- Go go1.27.3 darwin/arm64；GOMOD=本仓 go.mod；GOWORK 空；GOOS/GOARCH=darwin/arm64
- 宿主：Apple M4（Mac16,10），10 逻辑核，24 GiB，macOS 27.2.1（26B131）
- `go mod verify`：all modules verified（exit 0）
- 依赖面（`go list -m all` 30 条）：仅 modernc.org/sqlite v1.34.5 及其传递依赖（examples/ruoyi 测试环境）+ golang.org/x 族。runtime 依赖面见 03（core/kit 零第三方运行时依赖逐条验证）

## 已知并行工作干扰控制

- X-02 评测批跑（100 样本，4 并发，用户已授权）在独立验收期间运行：**基准测试与多轮 -race 全量推迟到批跑结束后的干净窗口**，避免测量污染；轻量门禁（build/vet/gofmt/audit/依赖检查）不受影响照常执行。
- 验收全程不修改生产实现、既有测试预期与 AGENTS.md/CI/Makefile；验收产物只落 `docs/acceptance/`。

## 文档完整性（验收输入 19 项）

全部存在，无缺口：AGENTS.md、production-acceptance.md(18662B)、acceptance-record.md(5503B)、acceptance-baseline.md(7732B)、agent-index.md、agent-queue.md(84866B)、roadmap-2027.md、roadmap-phase-5.md、roadmap-phase-6.md、technical-roadmap.md、distributed-ecosystem.md、ecosystem-reuse.md、api-freeze.md、architecture.md、core-api-spec.md、harness-and-boundaries.md、design/01-04、ai-friendly-deep-test.md、evals/README.md。

## 开发队列状态（冻结时点）

Phase 5 全部 DONE（H001–H017）；Phase 6 P6-01–05/07–11 DONE（H018–H028，含勘误 H018=P6-02、H022=P6-01、H023=P6-07）；P6-06 WAIT（X-01 发布授权）；X-02 评测 DOING（批跑在途）；X-08 五评审 WAIT。

## 每轮源码摘要复核口径

每轮开工重算 `shasum -a 256 docs/acceptance/evidence/stage0-manifest.txt` 与冻结值比对；不一致即登记版本漂移，分版本保存证据、不拼接。制品（ggo CLI 二进制）SHA-256 在干净窗口构建后补录（批跑在途期间暂缓构建，避免编译争用）。