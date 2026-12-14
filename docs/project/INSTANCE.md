<!-- SuperProject template v0.1.0 -->
# 实例记录（INSTANCE.md）

本文件由 `scripts/one-shot-init.sh` 或 `scripts/init-existing.sh` 机械生成。全部产品决策初始标记为 `UNKNOWN`，等待四轮问卷与八道 Gate（G1 / **G1.5** / G2 / G3 / **G3.5** / G4 / G5 / **G5.5**，原编号不重排）的人工确认。

PROJECT_CODE: SuperProject
PROJECT_NAME: UNKNOWN
INPUT_SOURCE: 现有项目一句话初始化指令 + 只读探测
GEN_DATE: 2026-12-13T07:22:45Z

## 一、本次输入

| 字段 | 值 | 来源 | 记录日期 |
|---|---|---|---|
| PROJECT_DESC | 用 SuperProject 初始化现有项目；目标目录 /Users/rs/Desktop/project/gGo-framework | 现有项目一句话初始化指令 + 只读探测 | 2026-12-13T07:22:45Z |
| PROJECT_NAME | UNKNOWN | 现有项目一句话初始化指令 + 只读探测（未显式给出则为 UNKNOWN） | 2026-12-13T07:22:45Z |
| PROJECT_CODE | SuperProject | 模板固定值 | 2026-12-13T07:22:45Z |
| INPUT_SOURCE | 现有项目一句话初始化指令 + 只读探测 | 本次运行参数 | 2026-12-13T07:22:45Z |
| GEN_DATE | 2026-12-13T07:22:45Z | 系统 UTC 时间 | 2026-12-13T07:22:45Z |

一句话原文：用 SuperProject 初始化现有项目；目标目录 /Users/rs/Desktop/project/gGo-framework

## 一·补 阶段 0 探测事实（现有项目初始化）

- 目标路径：/Users/rs/Desktop/project/gGo-framework
- 探索时间：2026-12-13T07:22:45Z（UTC）
- 技术栈：go.mod: module=github.com/ggo-framework/ggo；
- 已有规约：AGENTS.md 存在；docs/ 存在；
- 已有测试：UNKNOWN（未发现测试目录或 *.test.* 文件）
- 已有门禁：存在 CI 配置（详见第七节；来源: 文件存在性探测；日期: 2026-12-13T07:22:45Z）
- 上游状态：upstream/: 不存在；docs/upstream/merge-notes.md: 不存在（UPSTREAM_STATUS: pending）
- build 命令：候选: make build（来源: Makefile 目标 build；待轮 3 确认）
- test 命令：候选: make test（来源: Makefile 目标 test；待轮 3 确认）
- lint 命令：候选: make lint（来源: Makefile 目标 lint；待轮 3 确认）
- 探索结论只是事实，不等于用户答案；问卷项仍为 UNKNOWN，八道 Gate（含 G1.5 / G3.5 / G5.5）仍为 pending，书单五矩阵仍为 UNKNOWN。
- 明细报告：docs/discovery/superproject-discovery.md（请让 agent 读取后进入 bootstrap S-0E → S0 汇总 → S1 轮 1 问卷）。

## 二、决策总览

**全部决策待定。** 一句话初始化不回答任何产品问题；不得把本文件中的 `UNKNOWN` 当作默认答案，也不得据此编写业务代码。

2026-12-13 执行范围，用户在对话框确认，原话：“gGo是一个开源框架，产品定位已经明确，但后续需求可能需要问卷，按需启动全量环节”。四轮问卷与八道 Gate 全部保留、按需启动：在用户发起之前，不启动任何一轮问卷，也不确认任何一道 Gate，四轮保持 `UNKNOWN`，八道 Gate 保持 `pending`。agent 的理解（未经用户逐字确认）：轮 1 的产品定位不必现在回答，后续需求出现时再启动对应的轮次与 Gate。

## 三、四轮问卷状态

| 轮次 | 问卷文件 | 状态 | 值 | 来源 | 来源日期 | 记录日期 |
|---|---|---|---|---|---|---|
| 轮 1 项目定位 | questionnaires/01-project-positioning.md | UNKNOWN | UNKNOWN | UNKNOWN | UNKNOWN | 2026-12-13T07:22:45Z |
| 轮 2 需求材料 | questionnaires/02-requirements.md | UNKNOWN | UNKNOWN | UNKNOWN | UNKNOWN | 2026-12-13T07:22:45Z |
| 轮 3 技术约束 | questionnaires/03-tech-constraints.md | UNKNOWN | UNKNOWN | UNKNOWN | UNKNOWN | 2026-12-13T07:22:45Z |
| 轮 4 质量档位 | questionnaires/04-quality-bar.md | UNKNOWN | UNKNOWN | UNKNOWN | UNKNOWN | 2026-12-13T07:22:45Z |

轮末得到用户"确认"后，才把对应行的状态、值、来源与来源日期改为真实记录；用户答"暂无/跳过"时保持 `UNKNOWN` 并补记来源与日期。

### 三·补 轮 1~4 结构化小结（待各轮确认后填写）

| 轮次 | 结构化字段 | 当前值 | 来源与日期 |
|---|---|---|---|
| 轮 1 | 商业模式与当前阶段 | UNKNOWN | UNKNOWN |
| 轮 1 | OMTM 与产品阶段 | UNKNOWN | UNKNOWN |
| 轮 1 | 关键决策权归属 | UNKNOWN | UNKNOWN |
| 轮 3 | 主编程语言（用于语言惯用法校验） | UNKNOWN | UNKNOWN |
| 轮 4 | 质量档位与四项强度开关（档位 / 严格 TDD / 规格先行 / 依赖准入 / 技能行数上限 / 复杂度预算） | UNKNOWN | UNKNOWN |
| 轮 4 | 帧率与内存预算（L-D 启用填，对应 FRAME_BUDGET / MEMORY_BUDGET；未启用填 N/A） | UNKNOWN | UNKNOWN |

## 四、八道 Gate 状态（G1 / G1.5 / G2 / G3 / G3.5 / G4 / G5 / G5.5，原编号不重排）

| Gate | 产出 | 状态 | 确认人 | 确认时间 |
|---|---|---|---|---|
| G1 | docs/research/ 调研摘要、四层记录、竞品证据矩阵、UNKNOWN 清单 | pending | UNKNOWN | UNKNOWN |
| G1.5 | `docs/product/` 按 P 组启用的适用产出（定位 / 价值主张 / 战略 / 路线图 / PRD / 指标树 / 实验 / GTM / 前置映射 / README） | pending | UNKNOWN | UNKNOWN |
| G2 | docs/specs/constitution.md + docs/specs/ 规格树（EARS / Given-When-Then / 五层 / 本期不做 / 验收人 / OMTM） | pending | UNKNOWN | UNKNOWN |
| G3 | docs/architecture/plan.md（技术方案 / 依赖方向 / 限界上下文） | pending | UNKNOWN | UNKNOWN |
| G3.5 | `docs/design/` 按 D 组启用的适用产出（职责 / 机器可读契约 / 数据模型 / 状态并发 / 测试设计 / 四列矩阵 / README） | pending | UNKNOWN | UNKNOWN |
| G4 | docs/tasks/tasks.md + Analyze 核对结果 + AGENTS.md + 工具适配 + 技能裁剪 + validation-matrix + 书单映射核对（主体 9 + L 6 + D 6 + P 6 + C 6）+ 背诵测试 | pending | UNKNOWN | UNKNOWN |
| G5 | CI + Hooks + pre-commit + lint / 静态分析 / 测试 / 覆盖率阈值 | pending | UNKNOWN | UNKNOWN |
| G5.5 | `docs/coding/` 始终保留实现合约、DoD、安全编码与可观测性，其他编码资产按 C 组启用裁剪 + 运行时技能挂载 | pending | UNKNOWN | UNKNOWN |

未获人工确认不得跨 Gate；**产品设计（G1.5）、规格（G2）、详细设计（G3.5）、编码合约（G5.5）任一未确认，不写任何业务代码；G1.5 未确认亦不写任何规格**；不得把 `pending` 写成已确认。

## 五、书单模块启用矩阵（待轮 4 填写｜模块零~八 + L-A~L-F + D-A~D-F + P-A~P-F + C-A~C-F 五矩阵）

主体 9 模块（81 本）：

| 模块 | 启用状态 | 理由 | 确认轮次 |
|---|---|---|---|
| 模块零 | UNKNOWN | UNKNOWN | 轮 4 |
| 模块一 | UNKNOWN | UNKNOWN | 轮 4 |
| 模块二 | UNKNOWN | UNKNOWN | 轮 4 |
| 模块三 | UNKNOWN | UNKNOWN | 轮 4 |
| 模块四 | UNKNOWN | UNKNOWN | 轮 4 |
| 模块五 | UNKNOWN | UNKNOWN | 轮 4 |
| 模块六 | UNKNOWN | UNKNOWN | 轮 4 |
| 模块七 | UNKNOWN | UNKNOWN | 轮 4 |
| 模块八 | UNKNOWN | UNKNOWN | 轮 4 |

补编 6 组（L-A~L-F，共 36 本）：

| L 组 | 启用状态 | 理由 | 触发条件（轮 3） | 确认轮次 |
|---|---|---|---|---|
| L-A 方法论 | UNKNOWN | UNKNOWN | 所有项目 | 轮 4 |
| L-B 后端 | UNKNOWN | UNKNOWN | 服务化 / Serverless / 分布式 | 轮 4 |
| L-C 前端 | UNKNOWN | UNKNOWN | 含 Web / 跨端 UI | 轮 4 |
| L-D 桌面 | UNKNOWN | UNKNOWN | 含桌面客户端 / 原生 / 系统级 | 轮 4 |
| L-E 治理 | UNKNOWN | UNKNOWN | 生产级及以上 | 轮 4 |
| L-F 中文实战 | UNKNOWN | UNKNOWN | 国内团队 / 企业级 | 轮 4 |

补编 6 组（D-A~D-F，共 36 本）：

| D 组 | 启用状态 | 理由 | 触发条件（轮 3） | 确认轮次 |
|---|---|---|---|---|
| D-A 责任设计 | UNKNOWN | UNKNOWN | 所有项目 | 轮 4 |
| D-B 接口契约 | UNKNOWN | UNKNOWN | 对外 API / 跨模块调用 / 事件 | 轮 4 |
| D-C 数据模型 | UNKNOWN | UNKNOWN | 有持久化存储 | 轮 4 |
| D-D 测试设计 | UNKNOWN | UNKNOWN | 所有项目 | 轮 4 |
| D-E 状态并发 | UNKNOWN | UNKNOWN | 状态机 / 并发 / 实时 / 分布式重试 | 轮 4 |
| D-F 表达与可追溯 | UNKNOWN | UNKNOWN | 生产级及以上 | 轮 4 |

附录 P 组（P-A~P-F，共 36 本）：

| P 组 | 启用状态 | 理由 | 触发条件（轮 1 / 轮 3） | 确认轮次 |
|---|---|---|---|---|
| P-A 策略定位 | UNKNOWN | UNKNOWN | 所有项目 | 轮 4 |
| P-B 发现进阶 | UNKNOWN | UNKNOWN | 所有项目 | 轮 4 |
| P-C 产出物 | UNKNOWN | UNKNOWN | 所有项目 | 轮 4 |
| P-D 指标实验 | UNKNOWN | UNKNOWN | 有可观测上线 | 轮 4 |
| P-E 平台/AI | UNKNOWN | UNKNOWN | 平台 / 双边 / AI 能力 / 品类创新 | 轮 4 |
| P-F GTM 叙事 | UNKNOWN | UNKNOWN | 需对外发布或跨部门推动 | 轮 4 |

附录 C 组（C-A~C-F，共 36 本）：

| C 组 | 启用状态 | 理由 | 触发条件（轮 3） | 确认轮次 |
|---|---|---|---|---|
| C-A 构造可读性 | UNKNOWN | UNKNOWN | 所有项目 | 轮 4 |
| C-B 语言惯用法 | UNKNOWN | UNKNOWN | 轮 3 语言 / 框架确定后 | 轮 4 |
| C-C 重构与技术债 | UNKNOWN | UNKNOWN | 已有代码库 或 生产级以上 | 轮 4 |
| C-D 测试编写 | UNKNOWN | UNKNOWN | 所有项目 | 轮 4 |
| C-E 提交协作 | UNKNOWN | UNKNOWN | 所有项目 | 轮 4 |
| C-F 安全与可观测 | **强制（不可关闭）** | 安全底线，任何档位保留 | 所有项目 | 轮 4 |

本五矩阵由轮 4 质量档位问卷逐模块/逐组确认后填写，并决定哪些 skills / rules / design / product / coding 骨架被裁剪进项目；**未启用 L 组的 `templates/rules/arch-*.md.tpl`（6 个，渲染产物 `rules/arch-*.md`）与 `arch-review` / `adr` / `design-system` / `dependency-cycle`（4 个技能）不得渲染进项目；未启用 D 组的 `templates/rules/detail-*.md.tpl`（6 个，渲染产物 `rules/detail-*.md`）、`detail-design` / `api-contract` / `data-model-review` / `state-concurrency` / `traceability`（5 个技能）与 `templates/design/` 骨架不得渲染进项目；未启用 P 组的 `templates/rules/product-*.md.tpl`（6 个，渲染产物 `rules/product-*.md`）、`product-design` / `roadmap` / `experiment-design` / `product-positioning`（4 个技能）与 `templates/product/` 骨架不得渲染进项目；未启用 C 组的 `templates/rules/coding-*.md.tpl`（6 个，渲染产物 `rules/coding-*.md`）、`coding-implement` / `commit-checkpoint` / `self-repair-loop` / `secure-coding` / `observability-instrument`（5 个技能）与 `templates/coding/` 骨架不得渲染进项目**；**C-F 安全底线例外，任何档位都保留 `docs/coding/secure-coding.md` 与 `docs/coding/observability.md`**。主体 81 + 附录 L 36 + 附录 D 36 + 附录 P 36 + 附录 C 36 = **225 本**，五套编号独立校验、合并报告（⭐ 合计 38 个）。

## 六、上游状态

UPSTREAM_STATUS: pending

上游仓库的拉取、失败降级与合并记录属于 bootstrap 阶段 0；本文件不预设 `MERGED` 或 `UNREACHABLE`，实际结果写入 `docs/upstream/merge-notes.md` 后再同步到本节。

## 七、冲突记录

| 编号 | 冲突项 | 模板默认值 | 项目实际 | 上游沉淀 | 书单模块 | 裁决 | 来源日期 |
|---|---|---|---|---|---|---|---|
| C-1 | 根 `AGENTS.md` 的形态与规则可验证性（对应 G4） | 不超过 100 行、命令区开头、按 When 场景组织、每条规则带验证命令否则不得生效、含背诵测试（`templates/AGENTS.md.tpl`、`validators/check_agents_length.py`、`validators/check_rule_verifiability.py`） | 现行 `AGENTS.md` 46 行、3796 字符（已超出其自带的 3000 字符预算），导航式入口，无命令区、无 When 章节、无背诵测试；8 条硬规则中 2 条有 analyzer 规则（GGO002、GGO004），3 条可用 `go list` 校验，3 条无诚实可用的机械校验；其中 `func init()` 一条与 `kit/data/data_test.go:93` 的测试用 init 字面冲突 | 无（`docs/upstream/merge-notes.md` 不存在） | UNKNOWN（轮 4 待确认） | 已裁决（2026-12-13，用户在对话框确认）：采用差异稿并立即替换。`AGENTS.md` 已是差异稿的内容，只有文件头和缺口登记表的一个列头不同，67 行；替换前的原件见提交 `6c0bd96`，本行“项目实际”一栏描述的是替换前的状态。同时接受两点：3 条无验证命令的规则保留在验证缺口登记表，各自的选项留到 G4 裁决；预算由 3000 字符改为上游的 100 行上限。`AGENTS.md.suggested.md` 留档，文件头已标注已采用 | 2026-12-13 |
| C-2 | `docs/design/` 目录归属（对应 G3.5） | `design/*` 模板渲染到 `docs/design/`（`scripts/bootstrap/init-project.sh:155`） | `docs/design/` 已有 4 份设计规格（`01-core-internals.md` 至 `04-security-concurrency-perf.md`），属不得删改范围 | 无 | D 组 UNKNOWN（G3.5 待确认） | 已裁决（2026-12-13，用户在对话框确认）：保留现有目录。4 份既有规格不动，SuperProject 的设计骨架不放进 `docs/design/`。按上游脚本，S6 渲染会把不同名的模板文件直接新建在这个目录（同名文件走 `.suggested.md`），所以执行 S6 前要先定这些骨架的去向，或者不渲染。另外，上游校验器把 `docs/design/` 列为 SuperProject 托管文档域（`validators/layout.py:19-22`、`validators/check_placeholders.py:118-119`），采纳后既有 4 份规格会被当作实例产物接受占位符与旧命名检查（当前实测通过） | 2026-12-13 |
| C-3 | 门禁主从关系与轮 3 三条命令（对应轮 3、G5） | build、test、lint 候选取自 `package.json` scripts 或 Makefile 同名目标（`scripts/bootstrap/init-existing.sh:218-231`）；CI 为单一 `quality-gate` 任务并要求十个固定步骤名（`scripts/validation/self-check.sh:313-318`） | 硬门禁是 gofmt 检查、`go vet`、`go test -race -count=1 ./...`、`ggo check --mode=audit`（`.github/workflows/ci.yml:18-25`）；探测候选 `make test` 等于 `go test ./...`，不带 `-race` 与 `-count=1`；`make lint` 依赖未进 CI 的 `golangci-lint`；`make check` 不含格式检查与 audit（`Makefile:6-26`） | 无 | UNKNOWN | 已裁决（2026-12-13，用户在对话框确认）：三条命令与 CI 硬门禁一致，构建 `go build ./...`、测试 `go test -race -count=1 ./...`、Lint `go vet ./...`；格式检查与 `ggo check --mode=audit` 仍是硬门禁，SuperProject 校验为补充，不得放宽或绕过；探测到的候选（`make build`、`make test`、`make lint`）不采用。轮 3 启动时按此取值填写 | 2026-12-13 |
| C-4 | Hooks 与 CI 资产（对应 G5） | `.claude/settings.json` 的 PreToolUse 钩子须覆盖 Edit 与 Write（`validators/instance_contract.py:31`、`scripts/validation/self-check.sh:139-272`），并有 pre-commit 与 `.github/workflows/ci.yml` | 无 `.claude/`、无本地 git hooks、无 pre-commit；CI 权威在 GitHub Actions（`ci.yml` 与 `bench.yml`） | 无 | UNKNOWN | 已裁决（2026-12-13，用户在对话框确认）：都不引入。不生成 `.claude/settings.json` 与 pre-commit，不改 `ci.yml`、Makefile 与任何 hook。已知后果：实测 `self-check.sh --hooks` 对本仓库 rc=1（缺 `.claude/settings.json`），而它是 S6 渲染的前置条件（`scripts/bootstrap/init-project.sh:15-18`）。S6 渲染还会按轮 4 启用的模块把 `templates/` 下的模板落进目标（`init-project.sh:359-403`），其中包括仓库根的 `CLAUDE.md.tpl` 与 `.pre-commit-config.yaml.tpl`；按本次裁决这些文件不落地 | 2026-12-13 |
| C-5 | 架构与决策记录的文档位置（对应 G3） | 架构方案写 `docs/architecture/plan.md`（`scripts/bootstrap/init-project.sh:159-160`），评审记录写 `docs/decisions/adr/`（`templates/plan.md.tpl:44`） | `docs/architecture.md` 单文件承载架构与 ADR；无 `docs/architecture/` 与 `docs/decisions/` | 无 | UNKNOWN | 已裁决（2026-12-13，用户在对话框确认）：采用上游布局。G3 执行时新建 `docs/architecture/plan.md` 与 `docs/decisions/adr/`，现有 `docs/architecture.md` 保留为总览；现在不创建文件。两处并存的分工留到 G3 执行时写清。此结论与 `docs/superproject-eval.md` 第八节“不建议引入”第 5 条相反，以本裁决为准 | 2026-12-13 |
| C-6 | 阶段 0 探测事实与仓库实际不符（影响轮 3 输入） | 测试只认 `tests`、`test`、`__tests__` 目录与 `*.test.*`、`*.spec.*` 文件（`scripts/bootstrap/init-existing.sh:323-338`）；`package.json` 只看仓库根（`:190`）；`go.mod` 只读 `module` 行（`:171-176`） | 受版本控制的 `_test.go` 有 22 个，`go test -race ./...` 在 `6c0bd96` 上 rc=0（12 个包 ok）；`examples/ruoyi/ui` 下有 102 个 `.vue`、`.tsx` 等前端文件；`go.mod` 声明 `go 1.26.0` | 无 | C-B、C-C、L-C 的触发条件依赖这些事实，UNKNOWN | 已裁决（2026-12-13，用户在对话框确认）：以实测事实为准。生成的探测报告与“一·补”节保持原样、不手改；轮 3 的输入以本行为准，不以探测报告为准 | 2026-12-13 |

冲突按「用户本轮确认 > 探测事实 > 上游沉淀 > 书单原则 > 模板默认值」裁决；无法裁决时单独询问用户，不静默选择。

## 八、下一步

1. 请回答轮 1 项目定位问卷（questionnaires/01-project-positioning.md）。
2. 按 bootstrap S1 → S7 顺序推进：四轮问卷逐轮确认，G1 / G1.5 / G2 / G3 / G3.5 / G4 / G5 / G5.5 逐道人工确认；G1.5 未确认不得写规格，G3.5 未确认不得写代码，G5.5 未确认不得进入实现。
3. 规则生成属于 bootstrap S6；未经轮 3 命令与轮 4 档位确认，不调用 `scripts/generate-rules.sh`。
4. 2026-12-13 用户确认执行范围为按需启动：上面三步在用户发起之前不执行。第七节 C-1 至 C-6 已有裁决，其中 C-1 已落实（`AGENTS.md` 已替换），其余各项在对应的轮次或 Gate 启动时按裁决执行。
