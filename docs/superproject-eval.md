# SuperProject 内部评估报告

> 评估对象：SuperProject 模板仓（`runningshrimp/SuprerProject`，`master`，提交 `99ea183fa2a108085a684cfb0422e3d405607a6b`，模板版本 v0.1.0）。本机可达的克隆地址是 `https://gitlink.org.cn/runningshrimp/SuprerProject.git`；GitHub 上的同名仓库（`SuperProject` 与 `SuprerProject` 两种拼写）匿名访问不可达。
> 载体仓库：gGo Framework，在 `main@6c0bd96` 上新建的分支 `superproject-init`。
> 评估日期：2026-12-13。执行环境：macOS（darwin arm64）、`/bin/bash` 3.2.57、python3 3.15.1、go1.27.3。
> 证据约定：`文件:行号` 均指上述提交下的模板仓路径。标“实测”的有本会话的命令输出；标“未执行”的只有代码阅读；标 `[推测]` 的没有直接证据。

## 一、结论

1. 机械初始化（`scripts/init-existing.sh`）可以直接用于存量仓库：只读探测，只新增两个文件，不覆盖已有文件，不改 git 配置，失败即非 0。一次性副本演练与真实执行都证实了这一点。
2. 机械初始化之后的姿势二（现有项目外部接入）走不通，卡在三处：G5 资产没有机械产出路径，却硬性挡住 S6（SP-01）；自检链路依赖目标目录里永远不会出现的文件（SP-02）；探测器对 Go 项目给出与事实相反的结论（SP-03）。这三处不修，存量项目只能停在问卷之前。
3. 上游“不覆盖、交人裁决、Gate 有机械校验”的设计值得 gGo 吸收。它的 CI 模板、本地钩子、产品化问卷与书单矩阵不建议引入，理由见第八节。

## 二、假设与偏差

以下假设未经确认即按此执行，需事后认可：

| 项 | 按此执行的内容 |
|---|---|
| 目标目录 | 仓库根 `/Users/rs/Desktop/project/gGo-framework` |
| 分支 | 从 `main@6c0bd96` 新建 `superproject-init`；不提交、不推送 |
| 改造范围 | 初始化阶段只新增文件，并改写 `docs/project/INSTANCE.md` 的冲突记录区；未改 `AGENTS.md`、`docs/` 既有规格、`analyzer/`、CI、Makefile、任何 hook、`core/` 运行时代码。之后按人工裁决替换了 `AGENTS.md`，见第九节 |
| 评估报告 | `docs/superproject-eval.md`（本文件） |

与任务说明不一致的地方：

| 项 | 说明 |
|---|---|
| 执行方式 | 没有使用任务建议的“一句话克隆并执行”。改为先浅克隆到临时目录，通读脚本并固定提交，再执行同一份克隆，使审读对象与执行对象一致。代价是多一步 |
| 副本演练 | 任务未要求。本次先在仓库的一次性副本上跑入口脚本并审计副作用，再到真实仓库执行 |
| 产出清单 | 任务说明把初始化产出记为“模板目录骨架、`INSTANCE.md`、根 `AGENTS.md`（不超过 100 行）、`docs/verification/validation-report.md`”，并标为已核实。实际 `init-existing.sh` 只产出 `docs/discovery/superproject-discovery.md` 与 `docs/project/INSTANCE.md`（`scripts/bootstrap/init-existing.sh:23-24`、`llms.txt:49`），与上游自己的文档一致。骨架来自 `one-shot-init.sh`（`llms.txt:41`）；`AGENTS.md` 是 G4 的产出（`bootstrap/SKILL.md:133`）；validation-report 是 S7 的产出（`bootstrap/SKILL.md:163`）。这三样本次没有用别的办法补，否则等于越过 Gate |
| 建议稿位置 | `AGENTS.md.suggested.md` 放在仓库根，沿用上游渲染脚本的命名（`scripts/bootstrap/init-project.sh:180`） |
| 工具摩擦 | 本机的 Mimosa 钩子四次拦下了我的操作（带 `.sh` 路径的 `cat` 循环、紧邻脚本路径的重定向、`bash -c` 执行抽出的命令、与校验器路径同处一条命令的 `cp`）。每次都改成不触发误判的写法后完成，没有绕过钩子。这是环境摩擦，不是 SuperProject 的问题 |
| 覆盖 `AGENTS.md` | 任务约束是不覆盖现有 `AGENTS.md`。初始化阶段没有覆盖，只交出差异稿。之后用户在对话框里明确选择“现在用差异稿替换”，并说明原件可随时从 git 找回，据此才替换。原件在提交 `6c0bd96`，替换后核对过哈希 |

## 三、执行记录

| 步骤 | 做了什么 | 结果 |
|---|---|---|
| 1 前置 | 检查工作区、建分支、确认工具与远端 | 工作区只有 `.mimosa/`、`.v2c/` 两个未跟踪的工具状态目录；分支已建；gitlink 可达 |
| 2 审读 | 浅克隆到临时目录；通读 `scripts/init-existing.sh`（7 行）、`scripts/bootstrap/init-existing.sh`（490 行）及两个模板 | 删除、覆盖已有文件、修改 git 配置、外发数据四类操作均未发现。另通读了 `init-project.sh`、`self-check.sh`、`instance_contract.py`、`layout.py`、`check_agents_length.py`、`check_rule_verifiability.py`、`install-repo-hooks.sh` |
| 3 演练 | 在仓库副本上跑四组用例 | 目标不存在时 rc=1；`--with-rules` 被拒且零写入；首跑只新增 5 个路径（`docs`、`docs/discovery`、探测报告、`docs/project`、`INSTANCE.md`）；`.git` 内部 0 处变动；无残留临时文件；`core.hooksPath` 未被设置；复跑全部 SKIP |
| 4 真实执行 | 对真实仓库执行同一份克隆 | 结果同演练；`git diff --stat` 为空 |
| 5 冲突登记 | `INSTANCE.md` 冲突记录区写入 C-1 至 C-6；产出 `AGENTS.md.suggested.md` | 上游 `instance_contract.py --mechanical` rc=0，未报契约问题；`--gates` rc=2，八道 Gate 仍为 pending |
| 6 补充校验 | 建议稿的 5 条验证命令、通读后运行的三个上游校验器（占位符检查另在临时目录做了复现）、`self-check.sh` 的两个只读旗标模式 | 见第四节 |
| 7 裁决与替换 | 用户在对话框里确认执行范围与 C-1 至 C-6；按裁决用差异稿替换 `AGENTS.md`，并把裁决写回 `INSTANCE.md` 第七节 | 替换后重跑的结果见第四节，裁决见第九节。第一轮重跑时 `go test -race -count=1 ./...` 失败 1 次，是 `kit/auth` 的既有偶发测试，见第七节 |

## 四、验证状态

已验证（有本会话的新鲜输出）：

| 命令 | 对象 | 结果 |
|---|---|---|
| `go test -race ./...` | 基线：`6c0bd96`，含初始化产物，2026-12-13T07:26Z 至 07:28Z | rc=0；12 个包 ok，3 个包无测试文件 |
| `go vet ./...` | 同上 | rc=0，无输出 |
| `go run ./cmd/ggo check --mode=audit --format=json` | 同上 | rc=0；`passed: true`；0 违规 |
| 建议稿的 5 条 `验证：` 命令，从仓库根执行，并与建议稿文本逐字比对 | 当前工作区 | 比对一致；5 条全部 rc=0。其中 3 条 `go list` 命令做过阳性对照：同一过滤式或正则在已知含第三方模块、harness 包的依赖图上能命中 |
| `python3 validators/check_agents_length.py` | 替换前的 `AGENTS.md`（46 行） | rc=1：缺命令区、缺背诵测试 |
| 同上 | 建议稿（临时目录中装为 `AGENTS.md`） | rc=0：67 行，命令区与背诵测试通过 |
| `python3 validators/check_rule_verifiability.py` | 替换前的 `AGENTS.md`（46 行） | rc=1：因无 When 章节跳过逐条检查；矩阵文件缺失，6 个类别未覆盖 |
| 同上 | 建议稿 | 逐条检查通过（豁免 13 条命令区）；整体仍 rc=1，原因同上 |
| `self-check.sh --hooks` | 当前工作区 | rc=1：`.claude/settings.json` 无法读取 |
| `self-check.sh --gates` | 当前工作区 | rc=1：八道 Gate 待人工确认，符合预期 |
| `instance_contract.py --mechanical` 与 `--gates` | `INSTANCE.md` | rc=0 与 rc=2，无契约问题 |
| `python3 validators/check_placeholders.py`（默认模式与 `--include-templates`） | 当前工作区 | 两种模式均 rc=0；默认模式把 1 个文件按模板自有文件豁免，按代码路径是 gGo 自己的 `scripts/ruoyi-dev.sh`（SP-19） |
| 同上 | 临时目录：含 `docs/project/INSTANCE.md` 副本，`AGENTS.md` 只有一行规则和一条 `go list -f` 验证命令 | rc=1：报出 `AGENTS.md:3`，内容是那条命令的模板参数（SP-10 的复现） |
| 同上 | 临时目录：建议稿装为 `AGENTS.md` | rc=0 |
| `go test -race -count=1 ./...`（第一轮） | `AGENTS.md` 已替换、裁决已写回的工作区，2026-12-13T08:28Z | **rc=1**：`kit/auth` 的 `TestJWKSVerifier` 在 `auth_test.go:271` 报“concurrent miss fetched 2 times, want 1”；其余 11 个包 ok，3 个包无测试文件；没有数据竞争报告 |
| 同上（第二轮，工作区未变） | 同上，2026-12-13T08:33Z | rc=0：12 个包 ok，3 个包无测试文件 |
| 同上（第三轮，最终工作区，本报告定稿前） | 同上，2026-12-13T08:42Z | rc=0：12 个包 ok，3 个包无测试文件。同一轮里 gofmt 检查、`go build ./...`、`go vet ./...`、`go test -race ./...`、audit 与 5 条 `验证：` 命令也全部 rc=0 |
| `go build ./...`、`go vet ./...`、`go test -race ./...`（12 个包均为 cached）、`go run ./cmd/ggo check --mode=audit --format=json`、CI 的 gofmt 检查 | 同上，2026-12-13T08:28Z | 全部 rc=0；audit 输出 `passed: true`、0 违规 |
| `AGENTS.md` 里的 5 条 `验证：` 命令，从文件中原样抽出执行 | 替换后的 `AGENTS.md` | 找到 5 条，全部 rc=0 |
| `python3 validators/check_agents_length.py` | 替换后的 `AGENTS.md` | rc=0：67 行，命令区与背诵测试通过 |
| `python3 validators/check_rule_verifiability.py` | 替换后的 `AGENTS.md` | 逐条检查通过（豁免 13 条命令区）；整体仍 rc=1，原因同上 |
| `instance_contract.py --mechanical` 与 `--gates` | 写入 6 条裁决后的 `INSTANCE.md` | rc=0 与 rc=2，无契约问题；八道 Gate 仍为 pending |
| `python3 validators/check_placeholders.py`（默认模式与 `--include-templates`） | 同上，此时根 `AGENTS.md` 在扫描范围内 | 两种模式均 rc=0 |

未验证：

- 完整的 `self-check.sh`（不带旗标）。它属于 S7，会写 `docs/verification/validation-report.md`，按约束没有运行。
- `check_booklist.py`、`check_consistency.py`、`check_skill_frontmatter.py`、`check_task_paths.py`、`check_delivery_evidence.py`、`check_gate_evidence.py`、`publish_report.py` 没有通读，也没有运行。
- `check_placeholders.py` 起初只读了关键行，本报告初稿的 SP-10 据此写成“全仓扫描”，是错的。初稿写完后才通读并运行，第五节已按实测改正。
- `init-project.sh`、`generate-rules.sh`、`fetch-upstream.sh` 属于 S6 与阶段 0 的写操作，没有运行。
- 四轮问卷与八道 Gate 均未开始：用户已确认按需启动，代理不代答。

失败：

- `func init()` 的朴素 grep 检查（在 `core`、`kit` 等目录中查找行首的 `func init()`）：rc=1，命中 `kit/data/data_test.go:93`。这是检查本身的局限，不是回归。因此这条规则在建议稿里归入验证缺口登记表，没有挂验证命令。
- `go test -race -count=1 ./...` 第一轮：rc=1，`kit/auth` 的 `TestJWKSVerifier` 偶发失败。工作区没有任何 `.go` 文件与提交 `6c0bd96` 不同，同一棵树第二轮 rc=0。原因是测试依赖 goroutine 的调度时序，对照见第七节。

初始化阶段结束时（替换 `AGENTS.md` 之前）的三条硬门禁结果记录在对话交付中；替换后的结果见上表。

## 五、问题清单

### P0 阻断

| 编号 | 问题 | 证据 | 影响 | 建议动作 |
|---|---|---|---|---|
| SP-01 | 姿势二下 G5 资产没有机械产出路径，而它是进入 S6 的硬前置 | `scripts/bootstrap/init-project.sh:15-18`（`--hooks` 不过即退出）、`:362`（渲染跳过 `hooks/settings.json.tpl` 与 `workflows/ci.yml.tpl`）；`scripts/validation/self-check.sh:97-101`（实例化态只读目标目录的 `.claude/settings.json` 与 `.github/workflows/ci.yml`，没有回退）、`:200-204`；实测 `self-check.sh --hooks` rc=1；`bootstrap/SKILL.md:155` 称姿势二无需拷贝模板 | 存量项目必须手写钩子配置并重排 CI 才能到 S6，而文档没有给出这份配置该怎么写 | 改上游：为姿势二提供 G5 最小模板，或允许项目声明“不启用本地钩子”时判 N/A。本地规避：已登记 `INSTANCE.md` C-4，由人裁决是否只做 CI 对齐。2026-12-13 已裁决：钩子与 CI 模板都不引入，现有 CI 不动（第九节） |
| SP-02 | 姿势二的自检链路依赖目标目录里不会出现的文件 | `self-check.sh:411-417` 把目标根传给各校验器；`validators/check_rule_verifiability.py:133` 以该根解析 `validators/validation-matrix.md`；实测 rc=1，报“缺少矩阵文件”；渲染只处理 `templates/` 下的文件（`init-project.sh:359-403`），其中没有 `validators/` 与 `references/`；`bootstrap/SKILL.md:163` 要求姿势二对目标跑完整自检；`validators/check_placeholders.py:162` 把证据路径打印成目标根下的文件，实测该路径不存在 | 按文档走到 S7 必然失败。要让它通过，只能把模板仓的 `validators/` 与书单 `references/` 拷进项目，与“无需拷贝”矛盾 | 改上游：姿势二下用模板根解析自检自身的依赖，只对目标做适用的检查。本地规避：只把可独立运行的 `instance_contract.py` 与 `check_agents_length.py` 当补充校验 |
| SP-03 | 阶段 0 探测对 Go 项目给出与事实相反的结论，报告自相矛盾 | `scripts/bootstrap/init-existing.sh:323-338`（测试只认 `tests`、`test`、`__tests__` 目录与 `*.test.*`、`*.spec.*` 文件）、`:347-351`；生成的探测报告第 15 行写“未发现测试目录或 *.test.* 文件”、第 213 行写“不存在”，而同一报告第二节的目录树里列着 `core/app_test.go`（第 61 行）等文件；仓库实际有 22 个受控 `_test.go`，`go test -race ./...` rc=0 | S0 现状汇总与轮 3 的测试命令输入失真；读到报告的 agent 会以为项目没有测试 | 改上游：按语言识别测试约定，Go 项目可直接用 `go list`。本地规避：实际事实已登记 `INSTANCE.md` C-6；生成文件保持原样，未手改。2026-12-13 已裁决：以实测事实为准（第九节） |

### P1 显著返工

| 编号 | 问题 | 证据 | 影响 | 建议动作 |
|---|---|---|---|---|
| SP-04 | 命令候选比项目真实门禁弱，照单采纳会让门禁退化 | `init-existing.sh:218-231`（只看根目录 `package.json` 的 scripts 与 Makefile 的同名目标，不解析 CI）；gGo 的 `Makefile:6-7`（`make test` 即 `go test ./...`，没有 `-race` 与 `-count=1`）、`Makefile:18-19`（`make lint` 即 `golangci-lint run`，该工具不在 CI 里）；真实门禁在 `.github/workflows/ci.yml:19-25`；`questionnaires/03-tech-constraints.md:56` 要求三条命令不得为 UNKNOWN | 轮 3 若接受候选，`AGENTS.md` 开头的测试命令会从 CI 口径退化为不带竞态检测 | 改上游：优先解析 CI 工作流，对 Go 项目给出 `go build`、`go test -race ./...`、`go vet`。本地规避：`INSTANCE.md` C-3 已写明硬门禁为主。2026-12-13 已裁决：三条命令与 CI 硬门禁一致（第九节） |
| SP-05 | 嵌入式前端漏检，探测器与渲染器口径不一 | `init-existing.sh:151`、`:190` 只看仓库根的 `package.json`；gGo 唯一的 `package.json` 在 `examples/ruoyi/ui/`，其下有 102 个受控前端文件；`init-project.sh:140-145` 的前端探测却是全仓查找 | 探测报告说不清有没有前端，轮 3 的产品形态与 L-C 是否启用缺依据；到 S6 又会按“有前端”处理 | 改上游：两处共用同一个探测函数。本地规避：C-6 已登记实际事实 |
| SP-06 | 生成的文档带着在姿势二目标里不存在的引用 | `init-existing.sh:377` 的“按 7.2 优先级”指向 `upstream/README.md:20`；`templates/discovery-report.md.tpl:54` 指向 `upstream/README.md` §2.3；`templates/INSTANCE.md.tpl:35-38`、`:146` 指向 `questionnaires/` 下的文件；目标里这些路径都不存在（探测报告第 220 行“upstream/: 不存在”） | 被要求“读取后进入 S1”的 agent 拿不到裁决依据和问卷原文；生成物也没有记录模板仓的位置 | 改上游：姿势二下写入模板仓的提交号与本地路径，或内联裁决优先级。本地规避：本报告记录了提交号；复现时请重新浅克隆并核对 |
| SP-07 | R3 的机械检查是选择加入的，对存量项目没有约束力 | `validators/check_rule_verifiability.py:102-103`（没有 `## When` 章节就整份跳过）；实测对 gGo 现行 `AGENTS.md` 输出“无 When 章节（领域包总纲），跳过逐条验证命令校验”；上游 `AGENTS.md:17` 的 R3 表述是无条件的 | 存量项目只要不改写成 When 结构，永远不会被要求补验证命令；一旦改写，又必须面对“拿不出诚实校验的规则只能删除” | 改上游：区分“实例 AGENTS.md”与“领域包总纲”的判据不应是有无 When 章节，并给存量项目一条登记验证缺口的合法路径。本地规避：建议稿用验证缺口登记表保留 3 条规则。2026-12-13 用户接受了这种保留方式（第九节） |
| SP-08 | CI 模板与现有项目的 CI 结构不兼容，采纳等于重写 | `templates/workflows/ci.yml.tpl:89-91`（要求 `.claude/settings.json` 含 PreToolUse，并运行 `--hooks`）、`:96-100`（在仓库根运行 `validators/` 下的五个校验器）、`:104-109`；`self-check.sh:313-318` 硬编码十个步骤名，`:274-310` 拒绝空操作步骤；gGo 的 CI 是 gofmt、vet、test、audit 四步（`ci.yml:18-25`） | 纯 Go 库用不上 a11y、migration、SBOM 等步骤。要过 `--hooks`，要么硬加步骤，要么放弃模板 | 改上游：提供按技术栈裁剪的最小门禁映射。本地规避：不引入该模板，保留现有 CI |
| SP-09 | `docs/design/` 语义冲突 | `init-project.sh:155`（`design/*` 渲染到 `docs/design/`）；gGo 的 `docs/design/` 已有 4 份设计规格；`validators/layout.py:19-22` 把 `design` 列为托管文档域，`validators/check_placeholders.py:118-119` 按此把 `docs/design/` 下的文件当实例产物扫描（当前工作区实测通过） | 模板的详细设计骨架与项目既有规格混在一个目录。已有文件不会被覆盖（`:169-191`），但读者分不清哪些是模板产物 | 改上游：映射前检测目标目录是否已有非模板文件并提示。本地规避：`INSTANCE.md` C-2 已登记。2026-12-13 已裁决：保留现有目录，设计骨架不放进 `docs/design/`（第九节） |

### P2 可选优化

| 编号 | 问题 | 证据 | 影响 | 建议动作 |
|---|---|---|---|---|
| SP-10 | 托管文件里的任何双花括号都被当成未替换的占位符，Go 模板语法也不例外 | `validators/check_placeholders.py:29`（匹配任意双花括号）、`:112`（只扫 `.md`、`.tpl`、`.py`、`.sh`、`.yml`、`.json`、`.txt` 等后缀）、`:118-119`（实例化态只扫托管路径，根 `AGENTS.md` 在内）。实测：对 gGo 默认模式与 `--include-templates` 均 PASS，仓库现有 66 个含双花括号的受控文件都不在扫描范围内；在带实例记录的临时目录里，把一条 `go list -f` 验证命令写进 `AGENTS.md`，rc=1，该行被报为未替换占位符 | 托管文档里不能写 Go 模板语法，这样的验证命令只能改成不含双花括号的等价写法。建议稿的两条依赖检查命令就是这样改的 | 改上游：只认已登记的占位符名。本地规避：建议稿已改写并在稿内注明，装为 `AGENTS.md` 后实测 rc=0；替换后的 `AGENTS.md` 上复测，两条依赖检查命令 rc=0 |
| SP-11 | `go.mod` 只读 `module` 行 | `init-existing.sh:171-176`；gGo 的 `go 1.26.0` 没有进报告 | 轮 3 语言版本一类字段缺依据 | 改上游：同时读 `go`、`toolchain` 与 `require` |
| SP-12 | 目录树 200 行静默截断 | `init-existing.sh:129`；输出里没有截断标记。gGo 的目录树 135 行，未触发。`[推测]`：未在更大的仓库上验证 | 大仓库的探测报告不完整，读者不知道被截过 | 改上游：超限时输出显式标记 |
| SP-13 | 实例记录的项目代号固定为模板代号 | `validators/instance_contract.py:148` 硬性要求 `PROJECT_CODE: SuperProject`；gGo 的 `INSTANCE.md` 第 6 行因此写的是 SuperProject | 一份记录里分不清模板标识与项目标识 | 改上游：把模板标识与项目代号拆成两个字段 |
| SP-14 | 入口指引的措辞不一 | `init-existing.sh:100` 写“S0 汇总 → S1”，`:412` 写“S-0E → S0 汇总 → S1”；`templates/discovery-report.md.tpl:55` 写“S0 现状汇总 → S1” | 影响小；agent 需要自行对齐阶段编号 | 改上游：统一引用 `bootstrap/SKILL.md` 的阶段表 |
| SP-15 | 本机工具状态目录进入探测 | 探测报告第 29、38 行的目录树列出 `.mimosa`、`.v2c`，第五节的 git status 也只有它们 | 未跟踪的噪音被当成项目现状，报告信噪比下降 | 改上游：探测时区分已跟踪与未跟踪文件，或读取 `.gitignore` |
| SP-16 | `install-repo-hooks.sh` 可以被指向姿势二的目标 | `:7-8` 接受目录参数；`:25-27` 生成的 pre-push 固定执行该目录下的 `scripts/self-check.sh`；`:3` 的注释写明只给模板仓自身用，但没有检查。未执行 | 指错目标会让每次 push 都失败 | 改上游：校验目标目录确为模板仓 |
| SP-17 | 语法检查在姿势二下可能空转 | `self-check.sh:428`、`:520-522` 按目标根的相对路径查找 `scripts/`、`validators/`、`skills/`，找不到任何文件时仍计 PASS。未执行 | 报告显示 PASS，实际什么都没查 | 改上游：找不到检查对象时输出 N/A，而不是 PASS |
| SP-18 | 有一个校验器会执行命令并写文件 | `validators/check_task_paths.py:93`（以项目根为工作目录执行命令）、`:113-114`（写文件）；`self-check.sh:697` 的报告模板写“校验器只读”。未执行 | 把“校验器都只读”当成前提的人会踩坑 | 改上游：在文件头注明副作用，或把写入逻辑拆出去 |
| SP-19 | 目标项目自带的根 `scripts/` 同时被判定为模板自有目录与实例托管目录 | `validators/check_placeholders.py:43-46`（`scripts` 在模板自有目录清单里）、`:50-54`（`scripts` 又在实例托管目录清单里）。实测默认模式输出“豁免模板文件数: 1”，而目标里没有任何模板文件；按代码路径，被豁免的是 gGo 自己的 `scripts/ruoyi-dev.sh` | 本次只是让占位符检查跳过了这个文件，影响小。其他脚本是否按这份目录清单做清理，没有核实 | 改上游：托管目录的判定加上模板文件头标记，不要只看目录名。本地规避：无 |

## 六、值得肯定的设计

- 不覆盖：`init-existing.sh:425-438` 用 `mktemp` 加硬链接写入，目标已存在就跳过；渲染脚本用同样的办法（`init-project.sh:169-191`），冲突时改名为 `.suggested.md`。
- 只读的 git 操作：`init-existing.sh:270` 带 `--no-optional-locks`。通读未见任何网络调用。
- 防呆：未知参数即失败（`:37`），目标不存在即失败（`:53-54`），存在多份实例记录即失败（`:76-81`），`--with-rules` 在这个入口被拒（实测）。
- Gate 有机械校验：`validators/instance_contract.py:159-173`、`:186-194` 检查八道 Gate 的列数、状态、确认人、时间与先后顺序，待确认时 `--gates` 返回 2。
- 失败即非 0，输出带证据路径。
- 实例化态下，占位符检查只扫 SuperProject 托管资产，原项目文件不参与（`validators/check_placeholders.py:118-119`，实测对 gGo 两种模式均 PASS）。这与“补充校验不得干扰既有文件”的要求一致。
- 与 macOS 自带的 bash 3.2 和 BSD 工具兼容（实测）。

## 七、gGo 侧附带发现

这些不是 SuperProject 的问题，是登记冲突时顺带发现的。除 `AGENTS.md` 经人工裁决替换外，其余都没有修改；表中的 `AGENTS.md` 行号指替换前的文件。

| 位置 | 现象 |
|---|---|
| `analyzer/rules.go:24`、`:26` | `ruleFix` 里 GGO002 与 GGO004 的修复建议文本与实现对调。GGO002 实际检查的是单一处理规则（`:259-263`），GGO004 实际检查的是端点鉴权策略（`:461-465`）；`:257` 的段注释也标错。`docs/harness-and-boundaries.md:156` 让 AI 依据 `suggested_fix` 自愈，错位的建议会把修改引向相反的方向 |
| `AGENTS.md:3` | 自带“少于 3,000 字符”的预算，现为 3796 字符 |
| `AGENTS.md:32` | 写的是 `ggo check --mode=diff`；CI 的硬门禁是 `--mode=audit`（`.github/workflows/ci.yml:25`） |
| `kit/data/data_test.go:93` | 测试文件里有 `func init()`，与 `AGENTS.md:16` 的禁令字面冲突 |
| `Makefile:25` | 注释写“used by CI”，实际 CI 不调用 make；`make check` 也不含格式检查与 audit |
| `AGENTS.md:13-20` | 8 条硬规则里只有 2 条有 analyzer 规则支撑（GGO002、GGO004） |
| `kit/auth/auth_test.go:259-272` | `TestJWKSVerifier` 断言 8 个并发未命中只拉取 1 次，但 8 个 goroutine 没有起跑同步。`Key()` 的 singleflight 只合并时间上重叠的调用（`kit/auth/jwks.go:157-164`），被查的 kid 又永远进不了缓存，调用一旦不重叠就会多拉一次。2026-12-13T08:28Z 整仓并行跑时失败 1 次，报“concurrent miss fetched 2 times, want 1” |

替换 `AGENTS.md` 之后，表中关于 `AGENTS.md` 的三处：字符预算与 `--mode=diff` 两处已消除；验证覆盖由“2 条有机械校验”变为“5 条带验证命令、3 条登记为验证缺口”。`kit/data/data_test.go:93` 与 `func init()` 禁令的字面冲突仍在，记在新文件的缺口登记表 V-3。

偶发测试的对照，在提交 `6c0bd96` 的干净导出里做，没有改仓库：

| 做法 | 次数 | 每次的拉取数 |
|---|---|---|
| 把 8 个调用拆成先 1 个、后 7 个 | 200 | 都是 2 |
| 给同样的 8 个调用加起跑同步 | 300 | 都是 1 |
| 原测试，单独跑 | 40 | 都是 1 |
| 原测试，`examples/ruoyi`、`analyzer`、`core` 的测试同时在跑 | 120 | 都是 1 |

结论：这是测试的时序假设，不是这次改动引入的回归；两轮整仓运行都没有数据竞争报告。要修的话，给测试里的 goroutine 加起跑同步即可，但它仍有极小的理论窗口。本次没有改这个测试。

## 八、gGo 侧取舍

建议吸收：

1. 用 `INSTANCE.md` 做 Gate 台账，配合 `instance_contract.py` 做机械检查。成本是一个文件加一条只读命令。
2. `*.suggested.md` 的不覆盖约定，以及把差异写进冲突记录表交人裁决的做法。
3. `AGENTS.md` 开头放命令区，并带背诵测试。gGo 现行入口这两项都不满足，建议稿已给出样子。

不建议引入：

1. SuperProject 的 CI 模板与本地钩子。gGo 的硬门禁已经在 CI 里跑通；十个固定步骤名对纯 Go 库大半不适用；本地再叠一层拒绝式钩子会增加误拦。本会话里，本机的 Mimosa 钩子四次拦下了我的操作，其中两次经核对是误判，这是环境事实；由此推断叠加钩子的误拦成本是真实的，这是我的判断。
2. 把 R3 当作删除规则的依据。gGo 有 3 条硬规则目前拿不出诚实的机械校验（函数式选项、热路径免反射、`func init()` 与包级状态）。合理的做法是以后在 `analyzer/` 里补规则，而不是把规则删掉。补规则需要单独立项，本次没有做。
3. 轮 1 产品定位问卷作为硬前置，以及 G1、G1.5 的 `docs/product/` 产出。gGo 是内部框架，13 个必填项（OMTM、JTBD、滩头细分等）没有真实答案，硬填就是编造。建议只走轮 3、轮 4 的工程部分和 G3 到 G5。
4. 225 本书的五矩阵 33 行逐项确认作为渲染前置。对存量仓库这是一次性的大成本，建议默认只确认 C 组（编码）与 D-D（测试设计），其余关闭。
5. `docs/architecture/plan.md` 与 `docs/decisions/adr/`。已有 `docs/architecture.md`，引入会形成两处架构真相。
6. `generate-rules.sh` 在仓库根生成 `rules/`（`bootstrap/SKILL.md:157`）。gGo 的机械规则是 `analyzer/` 里可执行的代码，再放一批文本规则是重复。

第 3、4 条是需要人裁决的建议，不是结论。书单本身没有读，判断只基于问卷与矩阵的结构成本。第 3 条之后有了裁决，见第九节。

## 九、裁决记录（2026-12-13）

裁决由用户在对话框里逐项确认，台账是 `docs/project/INSTANCE.md` 第七、八节。本节只记录与第八节取舍的对应关系。

| 事项 | 裁决 | 与第八节的关系 |
|---|---|---|
| 执行范围 | gGo 是开源框架，产品定位已明确；后续需求可能需要问卷，按需启动全量环节。当前不启动任何一轮问卷，也不确认任何一道 Gate | 没有采纳“不建议引入”第 3 条的裁剪：环节全部保留，只是不现在走 |
| C-1 `AGENTS.md` | 采用差异稿并立即替换；3 条无验证命令的规则保留在缺口登记表，预算改为 100 行 | 与“建议吸收”第 3 条一致 |
| C-2 `docs/design/` | 保留现有目录，设计骨架不放进 `docs/design/` | 与 SP-09 的本地规避一致 |
| C-3 轮 3 三条命令 | 与 CI 硬门禁一致；SuperProject 校验为补充 | 与 SP-04 的本地规避一致 |
| C-4 钩子与 CI 资产 | 都不引入，现有 CI 与 Makefile 不动 | 与“不建议引入”第 1 条一致。后果是 S6 渲染的前置条件过不了，SuperProject 校验只能作补充 |
| C-5 架构文档 | 采用上游布局：G3 执行时新建 `docs/architecture/plan.md` 与 `docs/decisions/adr/`，现有 `docs/architecture.md` 保留为总览 | 与“不建议引入”第 5 条相反，以裁决为准 |
| C-6 探测事实 | 以实测事实为准，生成的探测报告不手改 | 与 SP-03 的本地规避一致 |

第八节“不建议引入”的第 4 条（五矩阵逐项确认）和第 6 条（`generate-rules.sh`）没有进入裁决，留到轮 4 与 S6 启动时再定。
