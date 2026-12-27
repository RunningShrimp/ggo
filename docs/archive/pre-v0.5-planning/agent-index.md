# gGo Agent 开发索引

**从仓库根目录的 [AGENTS.md](../AGENTS.md) 开始，再打开[任务队列与交接记录](agent-queue.md)。** 本文负责导航和接续，队列是任务状态的唯一记录。根据实际队列选项，已完成的工作不要从头重做。

**受托验收时**，先读[企业生产验收方案](production-acceptance.md)，复制[验收单](acceptance-record.md)，对照[首轮实测](acceptance-baseline.md)复跑当前候选。P5-17 交接功能、契约与工程证据，P6-07 分开列示预生产、灰度和持续运行结果。只读验收发现缺口时记录复验条件，不擅自改变实现或启动生产操作。已有两轮独立验收：[首轮](acceptance-baseline.md)与[第二轮 R2](acceptance/round2/00-acceptance-summary.md)（候选 a499a89，2026-12-14，四问 A/B PASS、C/D No-Go，用户已确认终裁）；新一轮验收另起目录，不与历史轮次拼接证据。

## 给新会话的启动指令

将下面一段连同包含本文和队列的工作树交给下一位 Agent。仅在用户要求执行开发时使用。

> 请在当前 gGo 工作树中连续完成已授权的 Phase 5 和 Phase 6 本地开发。先读 AGENTS.md，完成开工复述，再读 docs/agent-index.md 和 docs/agent-queue.md。优先恢复可接手的未完项，否则从上到下选择前置任务已完成且范围获准的第一项。先复现、再最小修改、最后验证。每完成一项，记录证据并立即推进下一项，不在计划、单次测试或阶段边界停下。遇到阻塞先尝试修复，仍受阻就写明原因和解除条件，转做独立任务。没有可推进项、用户要求停止或会话必须结束时，留下精确的恢复点。保留其他人的修改，不提交、不推送、不发布，不代替人工裁决或发起外部调用。

**适用范围。** 这段指令供用户交办一次连续开发任务。只读、审查、文档维护或限定单项的请求仍按当次范围执行。历史决策决定方案，不能替代当次执行授权。本文不会创建后台进程、自动唤醒会话或自行启动其他 Agent。

## 首次启动与恢复

从仓库根目录执行，先确认没有接错分支、缺文档或把他人的改动当作自己的成果。

```bash
git status --short --branch
git rev-parse --short HEAD
git diff --stat
git diff --cached --stat
go version
go env GOMOD GOWORK
ls docs/agent-*.md docs/*roadmap*.md docs/*ecosystem*.md
```

1. 核对本次指令、最近的[交接记录](agent-queue.md#交接记录)、实际 diff 和未跟踪文件。原始规划在 `6c0bd96` 工作树上编写，提交号相同不保证本地内容相同。未提交时要在同一工作树接续，或连同未跟踪文档与实现一起交接。不要用 reset、clean、stash 或覆盖文件来消除差异。
2. 先重查 BLOCKED 和 WAIT 的解除条件。有证据才改回 TODO。DOING 项先确认操作者已交接，核对最近一次失败及相关文件，复跑最小测试。仍有人在改同一范围时另选无冲突项。不要仅凭时间判定对方已退出。
3. 按队列表格顺序选第一项前置全部 DONE 的 TODO。只读该行所指的规格、源文件和测试。若代码已完成但记录缺失，先补验，避免再次实现。前置尚未完成的任务可以准备不依赖它的素材，不能提前宣告验收。
4. 开工前回读队列，写 DOING、操作者与本轮首个动作。中断前记录测试失败点和下一条命令。共享工作树时只改本人负责的记录，合并他人最近写入。表格不提供并发锁。

## 按问题找材料

| 要解决的问题 | 先读 | 再定位 |
|---|---|---|
| 哪项能做，做到哪里 | [队列](agent-queue.md) | [五项裁决](roadmap-2027.md#五项决策与裁决记录)、[明确不做](roadmap-2027.md#九明确不做的事) |
| 现状和历史承诺冲突 | [B1–B12 基线](roadmap-2027.md#二事实基线与核实结果) | [Phase 0–4 历史目标](roadmap.md)、现有源码和本次复现 |
| 分层、构造器、路由和错误 | [架构与 ADR](architecture.md)、[Core/Kit 契约](core-api-spec.md) | [内核设计](design/01-core-internals.md)、[kit 设计](design/02-kit-enterprise-modules.md) |
| 事务、队列、权限、首版迁移 | [Phase 5](roadmap-phase-5.md)、[B11 可执行反例](ecosystem-reuse.md#先解决-panic-后连接占用) | [权限与状态预期](roadmap-phase-5.md#近期试验)、[若依历史测试](ai-friendly-deep-test.md) |
| CLI、分析器、MCP 与快照 | [工具链规格](harness-and-boundaries.md)、[工具链设计](design/03-harness-tooling-design.md) | [analyzer](../analyzer/rules.go)、[CLI 分派](../cmd/ggo/main.go)、[MCP](../cmd/ggo/mcp/tools.go) |
| 分布式服务、外部兼容与生产试点 | [Phase 6](roadmap-phase-6.md)、[分布式验收](distributed-ecosystem.md#分布式验收) | [本地证据边界](distributed-ecosystem.md#实测与未验证范围)、[存储验证](ecosystem-reuse.md#怎样把候选升级到已验证) |
| 功能完整与生产稳定 | [分阶段判定](production-acceptance.md)、[验收单](acceptance-record.md) | [具名回归复跑](acceptance-baseline.md#复跑关键行为)、[止损条件](production-acceptance.md#四c-灰度与止损) |
| 安全、性能与验收 | [设计 04](design/04-security-concurrency-perf.md)、[共同硬条件](roadmap-2027.md#两阶段共同硬条件) | [CI](../.github/workflows/ci.yml)、[基准工作流](../.github/workflows/bench.yml)、[年度指标](roadmap-2027.md#七成功指标) |
| AI 评测与评分器 | [六维口径](roadmap-2027.md#ai-友好度与首次跑分)、[评测协议](../evals/README.md) | [题集](../evals/tasks.json)、[驱动](../evals/run.sh)、[汇总器](../evals/summarize.py) |
| 未来选题和人裁边界 | [技术路线](technical-roadmap.md)、[预研](technical-roadmap.md#十二项预研的验证入口) | [项目裁决记录](project/INSTANCE.md)。Phase 7–9 与预研不自动进入队列 |

## 每轮执行规则

**复现 → 修改 → 复验 → 交接 → 继续。** 一次只处理一个可独立验证的问题。先写或定位能失败的用例，确认失败来自目标行为。保留失败摘要和正确对照。按业务预期修实现，不能放松测试、修改已冻结答案或扩大 baseline。代码注释、规范、旧报告和实测有差异时记录偏差，按本次命令与已裁决行为判断。

- **局部通过。** 用当前任务的最小命令加速反馈。拟议命令必须先实现对应入口。对 `go test -json` 检查目标测试名、子例数量及 pass 事件，拒绝空集、skip 和“没有匹配测试”。管道取摘要时保留测试本身的退出码。
- **全量通过。** 在候选工作树上逐条执行下方命令。完成交接记录后在最终工作树上再核验。任一失败都不能报整体完成。若失败来自本轮，优先修复并重跑。若是无关的已有失败，记录可复现证据，相关项保留 BLOCKED，继续不依赖该失败的工作。
- **证据完整。** 在队列追加一条交接记录，写明基线、修改文件、用例、命令、返回码、实际计数与缺口，状态改为 DONE。下一项只要可执行就立即开始。历史通过记录不能证明后续工作树仍然通过。
- **有阻塞。** 先检查环境、文件与假设，尝试可逆替代路径。相同输入和相同失败不反复运行。若卡在权限、外部环境或需要改变未裁决的公开语义，记录所缺的具体条件，并继续其他路径。不得借机削弱安全、无限重试或动用生产资源。

### 全量命令

```bash
go build ./...
go test -race -count=1 ./...
go vet ./...
test -z "$(gofmt -l . | grep -v -e testdata -e '.gomodcache')"
go run ./cmd/ggo check --mode=audit --format=json
```

五条都须退出 0，audit 还须 `passed=true` 且 `total=0`。改 core、kit、示例或业务模块时执行 [AGENTS.md 第 27–29 行](../AGENTS.md#L27-L29) 三条依赖检查，另确认 go list 本身无错误。改 core 热路径必跑 `go test -bench=. -benchmem -count=6 ./core/...`。阶段验收按[共同硬条件](roadmap-2027.md#两阶段共同硬条件)补覆盖率、基准与同机对照。diff、单包测试和 make check 均不能替代五条命令。GitHub Actions 计费锁期间，`bash scripts/ci_local.sh` 一次执行上述五条、三条依赖边界与供应链扫描，是当前权威本地 CI 入口（容器演练统一用 podman）。

### 何时继续，何时交还

| 现场情况 | 下一步 |
|---|---|
| 首项已过或当前阶段仍有可做项 | 写入证据，按依赖顺序继续。无需逐项征求确认 |
| 公开安装、真实试点或模型预算尚未具备 | 继续可离线验证的夹具、兼容性、回放和报告工作。保留未验证项，不虚构外部记录 |
| 用户暂停、上下文即将耗尽或切换会话 | 保存 DOING 项、剩余失败和下一条命令。后继先核对本地差异，再接续，不重复已验证工作 |
| 只余外部阻塞或条件项 | 汇总每个具体阻塞与恢复条件，区分“本地工作已尽”和“全项目已完成”。不空转、不擅自扩到候选阶段 |
| 全部适用项完成 | 检查最终门禁、验收分母、未跟踪文件和未触发条件，给出一次总结。即使全部完成也不自动发布 |

## 不得由队列替代的决定

- 保留已裁决的 Apache-2.0 范围、Go 1.26.0 最低版本、首版前 API 迁移与契约审查。缺权属证据时只准备材料。发布、提交、推送、对外联系和发送代码需要相应明确授权。
- 业务侧可验证现有生态。core 仅标准库，kit 不增加第三方运行时依赖，不接入 harness。新增协议、驱动、公共语义变更按裁决范围处理。SSE 需两家独立试点同类需求，只开放最小包装器兼容改动。
- 评测仅批准 10 题、两组各 50 次的规模。未获模型、数据范围及费用授权前只做确定性校准。外部试点、生产切流和付费服务不能用本地通过替代授权。
- 不自行启动或确认 SuperProject 问卷和 Gate，不裁决 V-1 至 V-3，不改既有 CI、Makefile、钩子、AGENTS 或受保护规格。历史文档的偏差在任务记录和路线图中说明。

需要向用户提问时，优先使用对话框，一次处理一个决策。当前会话允许时预留 15 分钟回复，期间继续独立工作。超时仍记 WAIT，不视为同意。
