# evals 冻结协议（P5-16）

> 本文档冻结对照评测（evals/README.md 协议）的输入、工具与汇总口径。
> 任何冻结件变更（tasks/夹具/校准器/汇总器/工具集）都必须重跑十题校准并更新本表摘要，
> 否则旧跑分与新输入不可比，不得混合引用。

## 冻结基线（2026-12-13，P5-16）

- 仓库基线：HEAD `6c0bd96` + 未提交工作树（Phase 5 全部改动，见 docs/agent-queue.md H001–H015）。
- 工具链：go1.27.3 darwin/arm64（Apple M4）。Python 3（校准器/汇总器/自测）。
- 文件摘要（SHA256 前 16 位）：

| 文件 | 摘要 |
|---|---|
| evals/tasks.json | 92da74935251c9de |
| evals/run.sh | 668655845cade4e3 |
| evals/verify_fixtures.py | 656e1149a374476b |
| evals/summarize.py | c8a1e829418b5b99 |
| evals/summarize_test.py | b6cb1b89caea2b91 |
| evals/README.md | a6839f8735cb3795 |

> 2026-12-15（D-R3-08）：`verify_fixtures.py` 的 `--out` 缺省改为不写（显式给出才落盘）；摘要更新为 `656e1149a374476b`，十题校准复跑 CALIBRATION-OK 10 tasks（`docs/acceptance/round3/evidence/r3-dr308-regression.txt`）。

十题夹具摘要（baseline=缺陷起点，T01–T03/T06–T10 为 none 即原始树；reference=参考补丁；check=testdata 行为断言聚合）：

| 题 | baseline | reference | check |
|---|---|---|---|
| T01 | none | ec58ac1a2aeb647f | e985525b5c24cf86 |
| T02 | none | 04892f8161c00765 | 3413616058406196 |
| T03 | none | b0200286a5ab8618 | ce551e97145fb8d5 |
| T04 | c80f7342646c2613 | c6b110f6248c7d68 | d392aea570e92f09 |
| T05 | 012e459e804c2c0f | fb9d7da4e03ca639 | e5c4b52e6f73216f |
| T06 | none | 48d155f97c5ec65c | fda81a4b3a332e29 |
| T07 | none | 48e4ac1dc78dbffe | 60cf490c8a77cac9 |
| T08 | none | 4ae54fdf002840e4 | 594584cd0191102b |
| T09 | none | fd50c3fe35bb7c91 | 52ced7320d14a8ed |
| T10 | none | c228c9d28c026e56 | 05eba20104624ee7 |

## 冻结工具集合

- `ggo mcp` 五工具：ggo_project_map、ggo_endpoint_inspect、ggo_check_diff、ggo_run_behavior_test、ggo_contract_snapshot。
- 门禁：`go run ./cmd/ggo check --mode=audit --format=json`（违规密度分母）+ CI 五门禁（验证税计时范围）。
- 校准口径：十题原始起点（含 baseline 缺陷）跑 checks 必须失败；应用 reference.patch 后 checks + verify 全量必须通过（P5-15 证据：CALIBRATION-OK 10/10，evals/calibration.json）。

## 内容摘要（agent 输入）

- 每题输入 = 题目 prompt（tasks.json）+ `docs/core-api-spec.md` 摘要 + `ggo mcp` 五工具 + `ggo check` 门禁（见 evals/README.md 协议节）。
- runner 口径（2026-12-14 X-02 授权时冻结）：摘要 = AGENTS.md 全文（7012B）+ docs/core-api-spec.md 全文（13745B）；工具集合 = runner 内置 bash/read_file/write_file 三工具，ggo 门禁（check --mode=diff/audit）与 ggo mcp 五工具经 bash 可达——harness-on 系统提示注入上述摘要并声明入口，harness-off 仅通用 Go 工程师提示（不注入 gGo 文档、不声明 ggo 入口）；模型 MiniMax-M3.1-Flash，Anthropic 兼容端点（.env LLM_*）。
- 冻结含义：摘要内容、来源文档版本与工具集合在首次实测（X-02）前不得变更；实测中严禁中途换工具或补文档。

## 成本上限

- X-02 授权已落地（2026-12-14 00:14 用户授权「env 文件里有 llm api 可以做评测」），上限即日冻结如下：
- 每组次数：50（10 题 × 5 轮 × 2 组 = 100 次）。
- 模型与通道：MiniMax-M3.1-Flash，Anthropic 兼容端点（.env LLM_*；密钥不入仓、不入评测副本）。
- 每题时钟上限：agent 阶段 900 秒；verify 单命令 600 秒。
- 每题 token 上限：400,000（输入+输出累计；超限即停，该样本记 rework=true）。
- 总费用预算：费用由用户承担，按实际 token 用量记录（本节与汇总报告），不擅自披露。
- **实际用量回填（2026-12-14 08:42，首测完成后）**：有效 100 样本合计 28,557,470 tokens；三批作废 429 伪影样本（已隔离 evals/results/quarantine-*/）另有 1,839,962 tokens，总消耗 30,397,432 tokens。分任务用量（10 轮合计）：T01 736k、T02 1.55M、T03 1.43M、T04 790k、T05 3.33M、T06 4.11M、T07 4.22M、T08 4.20M、T09 4.02M、T10 4.17M。金额不披露（按各供应商计费口径由用户侧核对）。
- 可发送数据范围：本仓代码副本（rsync 排除 .env/node_modules/个人数据/构建产物）与 evals 任务集文本；不含任何外部私有数据。
- runner：evals/runner.py（新增文件；六个冻结脚本的 SHA256 不变）。
- 校准与自测不消耗模型：verify_fixtures.py 与 summarize_test.py 均为纯离线（合成样本仅写临时目录）。

## 六维汇总协议

- 样本契约字段（summarize.py 严格校验，缺失/类型不符/verify-only 占位一律拒收）：`task, group, round, pass(bool), tokens(int), seconds(num), verify_tax(num), rework(bool), violations(int), changed_lines(int)`。
- 配对：同一 `(task, round)` 的 harness-on / harness-off 两组齐全才计入；`--require-pairs 50` 不足即 exit 1。
- 六维：`pass_at_1`（组内通过率）、`tokens_median`、`verify_tax_median`、`seconds_median`（三者取中位）、`rework_rate`（返工均值）、`violation_density`（Σviolations×1000/Σchanged_lines，除零记 n/a）；全部保留 4 位。
- 汇总命令：`python3 evals/summarize.py --input "$RUN" --require-pairs 50 --metrics 6 --out evals/baseline.md`（evals/README.md 第 3 条）。
- 自测：`python3 evals/summarize_test.py`（7 用例：占位/缺字段/坏 JSON 拒收、50 对成表、49 对拒收、--metrics 校验）。
## 模型通道变更（2026-12-14，用户裁决）

- **作废对象**：本协议冻结口径中「模型 = MiniMax-M3.1-Flash（Anthropic 兼容）」的单一模型约定。
- **变更原因**：MiniMax Token Plan 用量上限耗尽，批跑于 86/100 处终止（HTTP 429 `已达到 Token Plan 用量上限…(2056)`）；42 个失败样本全部为 429 伪影（steps=0 零消耗或中途断），0 真实任务失败。用户裁决（对话框，2026-12-14）：**换备用通道（GLM）完成剩余任务**。
- **分段口径**：T01–T04（40 样本）= MiniMax-M3.1-Flash，runner=`anthropic-loop-v1`，样本保留于 `evals/results/`；T05–T10（60 样本）= GLM-5.3-flash（`https://open.bigmodel.cn/api/coding/paas/v4`，OpenAI 兼容 `/chat/completions`，Bearer），runner=`openai-loop-v1`，runner.py 新增 `--channel glm` 分派（消息/工具格式双向转换，语义与 anthropic 通道一致：同一 agent 循环、同一工具集、同一 verify/audit 判卷）。
- **隔离留痕**：原 T05–T09 的 46 份 Minimax 样本（含 42 份 429 伪影 + T05-on r1–r4 干净样本）整体移入 `evals/results/quarantine-minimax-429/`，不参与汇总、不删除。
- **不可比声明**：T01–T04 与 T05–T10 由不同模型产生，**跨任务段不可比**；六维汇总（`--require-pairs 50`）基于 100 样本全集计算，解读时必须带本节口径。每任务内两组（harness-on/off）模型一致，组间对比有效。
- **协议其余部分不变**：样本契约、六维定义、配对规则、时序/token 上限（900s/600s、400k）继续有效；本节与「内容摘要」「成本上限」两节冲突处以本节为准。

## 任务集 v2（2026-12-14 冻结；窗口实测已完成，130/130）

- **依据**：`evals/redesign-x07-proposal.md`（首测难度两极分化：T01–T04 100%、T07/T09/T10 0%、T05/T06/T08 90/30/50%；400k cap 饱和：tokens_median 401,564/371,189，16 样本触顶；changed_lines 含 testdata/ 膨胀）。
- **任务集**：`evals/tasks_v2.json`（13 题）——保留 T01–T06、T08；母题 T07/T09/T10 **退役**（v1 任务集与首测数据不变），各拆 2 子题：T07a（trace 中间件）/T07b（metrics 计数器）、T09a（事务回滚+主键冲突）/T09b（panic 回滚）、T10a（有界队列背压）/T10b（启停排空）。
- **分层 cap**：S=120k（T01–T04）、M=250k（T05/T06/T08+六子题）；`cap_tokens` 逐题写入 tasks_v2.json，runner 逐题生效；样本新增 `tier`、`cap_tokens`、`capped` 字段。**触顶样本标注 `capped=true`，汇总口径（是否计入 tokens_median）由窗口开启时的人裁决决定，本节不预设。**
- **计量修正**：`changed_lines` 统计排除 `testdata/` 目录与 `/.gocache/`、`/.gomodcache/` 缓存目录（diff 按当前文件跳过）——诚实违规密度口径；`verify_tax` 每次门禁调用补记 `gate_results[]`（命令+过/败）。缓存目录排除为冒烟一轮发现（agent 在工作副本内 export GOCACHE="$PWD/.gocache"，Go 构建缓存文本文件被 diff 计入致单样本 changed_lines≈6.3M）后补修。
- **离线校准**：`python3 evals/verify_fixtures.py --tasks evals/tasks_v2.json --out evals/calibration-v2.json` → **CALIBRATION-OK 13 tasks**（起点 checks 全失败、参考补丁 checks+verify 全过；报告 `evals/calibration-v2.json`）。
- **冒烟记录（冻结依据）**：窗口获批（2026-12-14 用户授权「X-07 实测窗口 同意开跑」）后按本协议顺序执行。冒烟一轮（T07a/T10b 各 1 轮 harness-on，GLM 通道）暴露 changed_lines 缓存膨胀 → runner 计量补修；冒烟二轮计量诚实：T10b pass=True tokens=158,551 capped=False changed_lines=38 gate_results 5 条；T07a pass=False tokens=269,277 capped=True changed_lines=0（触 cap 未落盘，诚实为 0）。一轮样本已作废重跑，results-v2 只保留二轮样本。
- **冻结登记（2026-12-14）**：协议 v2 就此冻结——13 题任务集（evals/tasks_v2.json）、分层 cap（S=120k/M=250k）、计量字段（tier/cap_tokens/capped/gate_results、changed_lines 排 testdata/ 与缓存目录）、--channel glm、全量批跑 python3 evals/runner.py --tasks evals/tasks_v2.json --out evals/results-v2 --rounds 5 --workers 4 --channel glm（13 题×2 组×5 轮=130 样本，含冒烟 2）。capped 汇总口径（触顶样本是否计入 tokens_median）留待人裁决，须在 summarize 与 08/12 文档回填前定；capped 标志已在样本层留痕，口径选择不需重跑。
- **向后兼容**：v1 `tasks.json`/`calibration.json`/首测样本与本节互不覆盖；runner 对无 `cap_tokens` 的 v1 任务沿用 `--tokens` 全局值。
- **实际用量回填（2026-12-14，X-07 v2 窗口完成后）**：有效 130 样本合计 27,323,617 tokens；批跑日志 147 条 done 行合计 27,360,272 tokens（差值≈36,655 为被清理的运输废样本）；另有早前被杀批次的未落盘部分消耗，无法精确重建但有界（多数死于传输错误早期）。分任务用量（10 轮合计）：T01 1.33M、T02 1.33M、T03 1.28M、T04 1.26M、T05 2.39M、T06 2.65M、T07a 2.64M、T07b 2.42M、T08 2.62M、T09a 2.38M、T09b 2.48M、T10a 2.38M、T10b 2.15M。金额不披露（按各供应商计费口径由用户侧核对）。

## v0.6-rc 任务集 v2 复测（2026-12-27，`REQ-SEC-014`）

- **基准防泄漏与 v0.6 对齐修复**：
  - 冒烟审查发现旧 `runner.py` 的 `EXCLUDES` 未排除 `evals/fixtures/`，agent 可直接读取 `reference.patch` 导致历史跑分失真。本次复测已将整个 `evals` 目录加入 `EXCLUDES`，并在 `run_verify` 前强制从仓内覆写还原 `eval_*_check_test.go`（反篡改保护）。
  - `docs/core-api-spec.md`、`examples/go.mod`（增 `contrib/obs/prom` 与 `prometheus/client_golang v1.25.0`）、`evals/tasks_v2.json`（更新 `T06`/`T07b`/`T10a`/`T10b` 提示）与 13 题 `evals/fixtures/*` 全部 rebase 至 v0.6 真实 API。
  - `build_system("harness-on")` 精简为 10 行通用硬规则 + `docs/core-api-spec.md` 全文 + Multi-Module CLI 命令（不再全文注入 `AGENTS.md` 与复述测试要求），保持公平对照与冻结上限（`S=120k`/`M=250k`、`GLM_THINKING=max`、`--channel glm`）。
- **文件摘要（SHA256 前 16 位）**：
  - `docs/core-api-spec.md`: `326a77ad4b864fec`
  - `evals/tasks_v2.json`: `2d38cd120d0cf4b0`
  - `evals/runner.py`: `7b2a4b10d5d04ea6`
  - `evals/verify_fixtures.py`: `2061cea483cf9871`
  - `evals/summarize.py`: `c8a1e829418b5b99`（未改）
  - `evals/summarize_test.py`: `b6cb1b89caea2b91`（未改）
  - `evals/calibration-v2.json`: `dcb3e1982680dc5b`
- **离线校准**：`python3 evals/verify_fixtures.py --tasks evals/tasks_v2.json --out evals/calibration-v2.json` → **CALIBRATION-OK 13 tasks**；`evals/summarize_test.py` 7/7 OK；`bash scripts/ci_local.sh` `LOCAL-CI PASS`。
- **实测范围与传输事件**：13 题 × 2 组 × 5 轮 = 130 样本（`evals/results-v2/`，已 `.gitignore`），`GLM-5.3-flash`（`openai-loop-v1`）；1 份零步 `HTTP 429 code 1302` 废样本（`T10a-harness-on-r1`）已删除并单并发补跑；另 6 份中途遇 `HTTP 429 code 1302`（`T07a-off-r3`、`T07b-off-r5`、`T08-on-r3`、`T09a-off-r1`、`T09a-off-r4`、`T10a-off-r2`）按规则保留并披露。
- **实际用量回填**：最终 130 份有效样本合计 **27,903,643 tokens**（`harness-on`: 13,924,146；`harness-off`: 13,979,497）。分任务（10 轮合计）：`T01` 1.29M、`T02` 1.33M、`T03` 1.30M、`T04` 1.28M、`T05` 2.44M、`T06` 2.57M、`T07a` 2.47M、`T07b` 2.49M、`T08` 2.37M、`T09a` 2.61M、`T09b` 2.63M、`T10a` 2.55M、`T10b` 2.58M。金额不披露。
- **六维汇总（`evals/baseline-v2.md`，`--require-pairs 65`）与口径解读**：
  - `pass_at_1`: `0.0923`（6/65）vs `0.0615`（4/65）；`tokens_median`: `253,429` vs `252,688`；`verify_tax_median`: `0.0588` vs `0.0588`；`seconds_median`: `177.0` vs `144.6`；`rework_rate`: `0.9692` vs `1.0`；`violation_density`: `405.9829`（95/234 行）vs `4.4383`（90/20,278 行）。
  - **关键失真与饱和披露**：（1）封堵 `reference.patch` 泄漏后，`GLM_THINKING=max` 在 `S=120k`/`M=250k` 下严重触顶（`harness-on`: 62/65 触顶、58/65 零改动；`harness-off`: 59/65 触顶、58/65 零改动），仅 `T05` 达到 5/5 vs 4/5、`T10a` 1/5 vs 0/5；（2）零改动样本上的违规计数来自 `eval_*_check_test.go` 缺失目标符号导致的确定性 `GOCOMPILE` 错误；（3）`T07a-harness-off-r1` 产生 `changed_lines=20,087` 离群值，拉大 `harness-off` 分母。
  - **结论**：本轮严格 `REQ-SEC-014` 四项门槛为 **2 PASS / 2 FAIL（整体 FAIL）**；与 2026-12-14 旧版（含 `reference.patch` 泄漏）**不可直接横向比较**。后续若重测“AI 原生”ROI，需关闭/降级 `thinking` 或上调 `cap_tokens`（如 `S=400k`/`M=600k`），并修复 `violation_density` 分母离群值与 `GOCOMPILE` 口径隔离。

## v0.6-rc 任务集 v2 修正复测（2026-12-27，`--thinking off`）

- **三项计量与防饱和修复**：
  1. `evals/runner.py` 新增 `--thinking {env,on,off}` 参数（默认 `env`，本次显式 `--thinking off` 向 OpenAI 兼容端点传 `thinking: {"type": "disabled"}` 并将 `thinking` 写入样本 JSON），避免 `GLM_THINKING=max` 在 `S=120k`/`M=250k` 下全盘触顶；
  2. `count_violations()` 拆分 `GGO001`–`GGO009` 架构违规（计入 `violations`）与 `GOCOMPILE` 编译错误（单列 `compile_errors` 字段），消除未完成代码时的确定性编译报错污染 `violation_density`；
  3. `changed_lines()` 仅统计 `.go`/`.mod`/`.sum`/`.json`/`.yaml`/`.yml` 变更并排除注入的 `eval_T*` 检查测试文件，消除临时文件离群膨胀；
  4. `docs/core-api-spec.md` 精简为 5,511 字节高信噪比 v0.6 速查；`--workers 3` 并发下全程 **0 个 `HTTP 429`**、**0 个 `agent_error`**。
- **文件摘要（SHA256 前 16 位）**：
  - `docs/core-api-spec.md`: `ba01ad652b6e244b`
  - `evals/runner.py`: `396fa6605156644f`
  - `evals/baseline-v2.md`: `252f4cf056a2e579`
  - `evals/tasks_v2.json`: `2d38cd120d0cf4b0`（未改）
  - `evals/calibration-v2.json`: `dcb3e1982680dc5b`（未改）
- **实测规模与用量**：13 题 × 2 组 × 5 轮 = 130 样本（`evals/results-v2/`，已 `.gitignore`），`GLM-5.3-flash`（`openai-loop-v1`，`thinking=false`）；总计 **`15,561,259` tokens**（`harness-on`: `8,606,323`；`harness-off`: `6,954,936`）。`agent_errors=0`，`audit_errors=1`（`T08-harness-on-r5` 空输出 `JSONDecodeError`）。分任务（10 轮合计）：`T01` 754,690、`T02` 1,243,983、`T03` 1,180,420、`T04` 961,181、`T05` 328,581、`T06` 2,130,913、`T07a` 892,442、`T07b` 1,245,528、`T08` 2,220,965、`T09a` 1,862,575、`T09b` 1,488,327、`T10a` 602,470、`T10b` 649,184。金额不披露。
- **六维汇总（`evals/baseline-v2.md`，`--require-pairs 65`）**：
  - `pass_at_1`: `0.6769`（44/65）vs `0.7692`（50/65）
  - `tokens_median`: `122,300` vs `81,060`
  - `verify_tax_median`: `0.2` vs `0.2353`
  - `seconds_median`: `49.9` vs `41.6`
  - `rework_rate`: `0.4154` vs `0.2462`
  - `violation_density`: `0.8359`（3 / 3,589 行）vs `3.6691`（11 / 2,998 行）
- **`REQ-SEC-014` 四项门槛**：**1 PASS / 3 FAIL（整体 FAIL）**——仅 `violation_density` 显著胜出（4.4× 更低）。
- **核心根因（夹具与 `GGO008`/prompt 矛盾）**：
  - **`T09a`/`T09b`（`on` 1/5、4/5 vs `off` 5/5、5/5；`off` 产生 10/11 条 `GGO*` 违规）**：`harness-on` 严格遵守 `GGO008` 实现函数选项 `NewPaymentLedger(opts ...Option) (*PaymentLedger, error)`（0 违规），却因冻结夹具 `eval_T09a_check_test.go` 直接调用非选项形态 `NewPaymentLedger(db)` 而编译失败；`harness-off` 无视 `GGO008` 全过但 10/10 违规。
  - **`T03`（`on` 0/5、`comp=60` vs `off` 1/5、`comp=9`）**：prompt 要求 `Reserve(ctx, sku, qty)` 而冻结测试调用无 `ctx` 的 `Reserve(sku, qty)` 及 `NewOrderService(repo, WithStockReserver(stock))`，`harness-on` 按 prompt 与 `GGO008` 编写反而撞上夹具失配。
  - **`T02`（`on` 0/5 vs `off` 0/5）**：`core/contract.KindInvalidArgument` 默认映射 HTTP `400` 而测试要求 `422`，双组均在写 400→422 改写中间件前触 `S=120k` 上限。
  - **结论**：本轮修正了模型饱和与计量噪音，**清晰暴露 `evals/fixtures/` 本身与 `GGO008` / prompt 存在契约冲突**；须先修订这些冲突夹具（而非修改框架规则）后，方可再做公平的 `REQ-SEC-014` 复核。

## v0.6-rc 任务集 v2 夹具对齐复测（2026-12-27，`--thinking off` + `GGO008` 对齐）

- **契约对齐与提示词修正**：
  1. **`T02`**：移除旧 v0.4 400→422 中间件 hack，改为 `core/httpx` 原生声明式 `validate:"min=1,max=100"` / `validate:"min=0"`（自动返回 HTTP `422` `VALIDATION_FAILED`）；`eval_T02_check_test.go` 移除 prompt 未要求的 `ORDER_PAGINATION_INVALID` 硬编码断言。
  2. **`T03`**：prompt 中 `Reserve(ctx, sku, qty)` 与 `eval_T03_check_test.go` 及现有 `OrderService.Create` 统一为 `Reserve(sku, qty)`。
  3. **`T09a` / `T09b`**：prompt、`eval_T09*_check_test.go` 与参考补丁全部改为符合 `GGO008` 的函数选项构造器 `NewPaymentLedger(WithLedgerDB(db))`（临时目录 `ggo audit` 返回 `passed: true, total: 0`）。
  4. **`docs/core-api-spec.md`（精简至 `3,857` 字节）与 `evals/runner.py`**：精确限定 `GGO008` 仅适用于返回 `error` 的导出 `New*` 构造器；明确注明 `validate:` 标签失败由框架自动回 `422`；工具提示建议单命令串联 `go test` 与 `ggo audit`；`count_violations()` 在 stdout 为空时附带 stderr。
- **文件摘要（SHA256 前 16 位）**：
  - `docs/core-api-spec.md`: `07fca4bee1302289`
  - `evals/tasks_v2.json`: `e6a5c6c3201083ca`
  - `evals/runner.py`: `6082c9e254f201dc`
  - `evals/calibration-v2.json`: `e15d29390e21b9ee`
  - `evals/baseline-v2.md`: `ecc9c6cdd72a81fd`
- **离线校准**：`CALIBRATION-OK 13 tasks`；`T02`/`T09a` 临时补丁 `ggo audit` 均 `passed: true, total: 0`；`summarize_test.py` 7/7 OK。
- **实测规模与用量**：13 题 × 2 组 × 5 轮 = 130 样本（`evals/results-v2/`，已 `.gitignore`），`GLM-5.3-flash`（`openai-loop-v1`，`thinking=false`，`--workers 3`）；**0 `HTTP 429`、0 `agent_error`、0 `audit_error`**；总计 **`12,576,870` tokens**（`harness-on`: `6,209,991`；`harness-off`: `6,366,879`）。分任务（10 轮合计）：`T01` 519,606、`T02` 824,075、`T03` 1,009,816、`T04` 949,118、`T05` 406,782、`T06` 1,921,883、`T07a` 706,043、`T07b` 1,287,411、`T08` 1,918,680、`T09a` 1,032,419、`T09b` 1,051,533、`T10a` 497,222、`T10b` 452,282。金额不披露。
- **六维汇总（`evals/baseline-v2.md`，`--require-pairs 65`）**：
  - `pass_at_1`: **`0.8923`**（58/65）vs `0.8154`（53/65）→ **`+0.0769`（PASS）**
  - `tokens_median`: **`83,090`** vs `95,389` → **`−12.9%` 更省（PASS）**
  - `verify_tax_median`: **`0.1818`** vs `0.2143` → **`−15.2%`**
  - `seconds_median`: **`39.7`** vs `45.9` → **`−13.5%` 更快**
  - `rework_rate`: **`0.1231`** vs `0.2154` → **`−42.9%`（PASS）**
  - `violation_density`: `0.3246`（1 / 3,081 行）vs `0.3212`（1 / 3,113 行）→ **1 vs 1 持平、仅因少改 32 行差 `0.0034`（严格不等式 FAIL）**
- **结论**：`REQ-SEC-014` 四项硬门槛达成 **3/4 PASS（PASS：通过率、返工率、Token；严格 FAIL：违规密度 1 vs 1 因分母差 32 行相差 `0.0034`）**。唯一 2 条 `GGO*` 违规分别为 `T07b-harness-on-r4`（触 cap 后保留 1 条）与 `T08-harness-off-r4`（1 条）。金额不披露。

## Stage 0 补充统计（S0-T12，REQ-V2-S0-014）

`--metrics 6` 仍按冻结协议生成六维表。汇总器在原表后追加并行统计，历史报告与原有门槛保持不变。

- `violations_per_task` 用组内全部架构违规数除以该组有效任务样本数。同一题每轮计一个样本，零改动样本也计入分母。单次任务可能出现多条违规，因此均值可以超过 1。原 `violation_density` 继续按每千行改动计算，总改动为零时显示 `n/a`。
- `violations_per_task_ci95` 报告每组均值的双侧 95% Bootstrap 百分位置信区间。将同题各轮放在一起，按题号排序，每组用独立的 `random.Random(0)` 有放回地抽取与原题数相同的题目，保留抽中题目的全部轮次。每次重新以违规总数除以样本总数。共重复 10,000 次，取第 2.5 和 97.5 百分位（`statistics.quantiles(n=40, method="inclusive")`），最后四舍五入至小数点后四位。
- 同一题的重复运行可能相关，按题重采样可保留这种关联。只有一道题或所有题的均值相同时，重采样区间会退化成一个点。此时无法从样本估计未观察到的波动。组内区间不能用于判定组间差异或统计不劣。

本次增补的 SHA256 前 16 位为 `evals/summarize.py` 的 `5673b2273b2bb92b` 和 `evals/violations_per_task_test.py` 的 `9ec028101c1beeb8`。离线验证命令和历史样本复算见[Stage 0 评测报告](../docs/sdd/v1.0-ga-eval-report.md)。

在 `cbb76af` 的独立副本上加入本次汇总器与新增测试，离线校准覆盖当前任务集的全部 13 题，输出 `CALIBRATION-OK 13 tasks`。原有和新增的汇总器自测共 10 项均通过。

## Eval v3 配对协议（S3-T10，REQ-V2-S3-012）

### 题集与校准

`tasks_v3.json` 按原顺序保留 v2 的 13 项任务，新增 6 个独立缺陷（共 19 题；原 v1.6.0 的 `T14a`/`T14b` 随 `contrib/mcp` 退役移除，历史运行存档保留于 `evals/results-v3/` 与 `evals/baseline-v3.md`）。两组使用相同的源码快照、题面、模型、思考模式、轮次、预算和行为检查。每个样本有独立工作副本。验证前从可信目录重新注入检查，并在题目所在模块统计 GGO 违规和 GOCOMPILE 诊断。

| 题号 | 验证目标 |
|---|---|
| T11a、T11b | 跨服务 W3C 父子关系和取消传播（进程内 OTel `SpanRecorder`） |
| T12a、T12b | 支付重放幂等和 Outbox 重试顺序 |
| T13a、T13b | 以进程内 OTel `SpanRecorder` 识别 N+1，区分缺失订单和存储故障 |

在仓库根目录运行以下离线检查。每题的缺陷版本必须先失败，参考补丁必须通过行为检查和整包验证。新增题还要求失败输出包含指定断言，防止编译错误被算作成功复现。探针独立启动真实 HTTP 夹具和 stdio MCP 服务（`ggo_smoke_call`），校验 HTTP 状态码、32 位 hex `trace_id`、`latency_ms` 与契约问题字段。校准结果不得充当模型样本。

```sh
python3 evals/verify_fixtures.py --tasks evals/tasks_v3.json
python3 evals/verify_probes.py
python3 evals/summarize_test.py
python3 -B -m unittest discover -s evals -p '*_test.py'
```

### 运行与隔离

当前 `ggo mcp` 完整工具清单（6 个工具）：`ggo_check`、`ggo_map`、`ggo_delta`、`ggo_run_behavior_test`、`ggo_contract_snapshot`、`ggo_smoke_call`。

两组均有文件读写和命令工具。harness-on 额外获得规则、API 参考和审计提示。T11、T13 的 harness-on 还可使用固定目标诊断工具 `ggo_smoke_call`：重建当前样本并提交夹具定义的回环请求，返回 `{trace_id, status, latency_ms, content_type, body_preview, contract_issues, truncated}`。模型不能通过工具参数改变地址。（原 `ggo_trace_inspect`、`GGO_DEV_TRACE_PEERS`、`kit/obs.TraceBuffer`、`otelobs.NewTraceBufferProcessor` 与 `/debug/traces` 已随架构精简退役；历史 v1.6.0 实测记录见下方归档段落。）

本机 v3 执行器使用 macOS 的 `sandbox-exec` 与 APFS 写时复制。预热只在可信副本进行，各样本单独复制 Go 编译缓存。模型命令默认断网。仅题集登记的精确验证命令和探针可启用本机 IPv4 TCP。Darwin 的 localhost 规则仍可能允许通配监听，固定验证命令也会运行样本中的代码。请在受控开发机运行。其他系统可执行校准器和统计脚本，在线执行器缺少隔离能力会退出。模型只接收任务所需的仓库内容与工具输出，副本排除 `.env`、评测答案和历史结果。原始记录保留在忽略目录内。

在线评测会向配置的模型服务发送提示词和工具结果，并消耗额度。当前活动题集为 19 题（`tasks_v3.json`；原已退役 `T14a`/`T14b` 的 40 个样本与日志已移至 `evals/results-v3/archived-t14/`），`evals/results-v3/` 活动窗口为 19 题 × 2 组 × 5 轮 = 95 对，沿用 S 级每样本 120,000、M 级 250,000 tokens。每次请求返回后检查用量，最后一次回复可能超出预算。达到上限的样本保留并标注。复跑时匹配的已完成样本可跳过。传输错误、审计失败或配对缺失时禁止发布结论。注意：`evals/paired.py` 仅将第 59–60 行的任务数守卫从 `21` 调整为 `19` 以对齐已退役的 `T14a`/`T14b`，全部统计检验与 ROI 门禁阈值相对 `f5a9868` 保持字节级不变。

```sh
python3 evals/runner.py --protocol v3 --tasks evals/tasks_v3.json --out evals/results-v3 --rounds 5 --workers 3 --channel glm --thinking off
python3 evals/summarize.py --protocol v3 --input evals/results-v3 --rounds 5 --require-pairs 95 --tie-epsilon 0.05 --require-gates --out evals/baseline-v3.md
```

### 统计和判定

按题号与轮次一一配对。对全部指标计算 on 减 off 的差，按题整簇有放回重采样 10,000 次，保留同题全部轮次与两组配对，随机种子为 0。报告百分位法 95% 置信区间和密度差有效抽样次数。通过率与返工率使用双侧精确 McNemar 检验。tokens 和秒数用双侧配对 Wilcoxon 符号秩检验，去除零差，平级取中秩。检验结果描述不确定性，同题多轮可能相关。

- `pass_at_1` 必须提高，`rework_rate` 和 `tokens_median` 必须下降，比较使用未舍入的值。
- 主门禁 `violations_per_task` 以组内违规总数除以样本数，包括零改动样本。均值差及其配对 95% 区间上界都必须不大于 0。
- 副门禁 `violation_density` 按组内每千行改动的违规数计算。绝对差不超过 0.05 或两组总违规各不超过 1 条时记为 `tie`。平局和下降通过，上升或分母为零不通过。Fisher 双侧精确检验的每组两个单元格为违规数和改动行数减违规数。单元格为负或分母为零时 p 值记为 `n/a`。
- `compile_errors` 汇总编译诊断数，`capped_rate` 为达到 token 上限的样本比例。`trace_tool_calls_median` 统计每样本显式请求回查的次数中位数。`smoke_call_success_rate` 统计返回 2xx、有 Span 且无 Trace 错误的调用占比，未调用时为 `n/a`。预期 404 等业务错误按行为测试判分，单独报告诊断成功率。
- 只有 `--require-gates` 核对完整题集与配对后才给出 ROI 结论。拒收样本或门禁失败时命令返回非零。历史 v2 的题集、基线、原始样本和本文件的既有段落保持冻结。

### 离线校准记录（2026-12-27）

两轮全量校准均为 `CALIBRATION-OK 21 tasks`，隔离副本的 `verify_probes.py` 返回 `PROBES-OK 4 tasks, 8 calls`。T11a 两个管理端的同链路 Span 数由 1、0 变为 2、1，T11b 从 500 变为 504，T13a 从 5 个 Span 变为 2 个，T13b 从 500 变为 404。下表记录本次校准的 SHA-256 前 16 位。

| 文件 | 摘要 |
|---|---|
| `evals/tasks_v3.json` | `4576ce62b583282d` |
| `evals/verify_fixtures.py` | `a2caf9303838e782` |
| `evals/verify_fixtures_test.py` | `cb957bf034c6604e` |
| `evals/verify_probes.py` | `37027d20f20927ac` |
| `evals/runner.py` | `81f8760c4492ed8d` |
| `evals/runner_test.py` | `34f19c2db5499df0` |
| `evals/probe.py` | `946f514eb199206a` |
| `evals/isolation.py` | `c0f6e99c9b367eee` |
| `evals/isolation_test.py` | `75af022ab14c1140` |
| `evals/summarize.py` | `25048b734ca3557f` |
| `evals/summarize_test.py` | `96a0de27521202f4` |
| `evals/paired.py` | `9098e1e05cd16d3e` |
| `scripts/dev_smoke.py` | `0c83d43992bd3ac4` |

### 沙箱阻断轮次隔离记录（2026-12-28）

首轮 210 样本（历史报告留档于提交 `4594f45` 的 `evals/baseline-v3.md`，原始文件已隔离至 `evals/results-v3/quarantine-sandbox/`）中 `evals/isolation.py` 未放行 `DEV`/`GOROOT`/`MODCACHE` 祖先元数据与 `/private/var/select/developer_dir`，导致沙箱内 `clang`（`posix_spawn failed`，使 `T07b` 10/10 构建失败）与 `python3`（`realpath: Operation not permitted`，使 `T01`/`T02`/`T06`/`T09a`/`T09b` 反复编辑失败触顶）不可用。已修复 `evals/isolation.py` 并以 `isolation_test.py` `test_cgo_race_and_python_in_sandbox` 守卫（同时设置 `GIT_CONFIG_NOSYSTEM=1` 消除 `/etc/gitconfig` 告警噪音），同步刷新 `docs/core-api-spec.md` 至 v1.6/SDD v2 精简速查。

### Eval v3 实测记录（2026-12-28，沙箱修复后）

- **GLM-5.3-flash 部分轮次隔离**：完成 `T01`–`T08` 共 89 份有效样本（`0` vs `0` 违规，`T02`/`T06`/`T07b` 均 `5/5`，通过率 `42/45 = 93.3%` vs `40/44 = 90.9%`，验证沙箱修复彻底生效），随后触发周/月配额 `HTTP 429 code:1310`；有效样本隔离至 `evals/results-v3/quarantine-glm-partial/`，102 份 429 样本隔离至 `evals/results-v3/quarantine-glm-429/`。
- **DeepSeek-Flash 完整 210 样本实测**（`--channel minimax --thinking off --workers 3`，启用 `LLM_API_KEY` + `LLM_API_KEY1` 多 Key 轮换与配额快速止损；早先 3 份在途 429 样本隔离至 `evals/results-v3/quarantine-minimax-429/`）：
  - **规模与用量**：21 题 × 2 组 × 5 轮 = 210 样本（105 对），**0 `agent_error`、0 `audit_error`、0 `compile_errors`、0% `capped`**；总计 `4,518,658` tokens（`harness-on`: `1,978,122` vs `harness-off`: `2,540,536`，**−22.1%**）。金额不披露。
  - **核心指标**（[baseline-v3.md](baseline-v3.md)）：
    - `tokens_median`：`18,559` vs `23,296`（**−20.3%**，95% CI `[-8558.0000, -1801.0000]`，Wilcoxon `p = 2.2752984e-07` → **PASS**）
    - `violations_per_task`：`0.0`（0/105）vs `0.019`（2/105，均在 `T09a-harness-off-r2`），95% CI `[-0.0571, 0.0000]` → **PASS**
    - `violation_density`：`0.0` vs `0.6223`（Fisher `p = 0.20084347`）→ **`win`**
    - 实时探针使用率：`T11a`/`T11b`/`T13a`/`T13b` 全部 `5/5`（20/20 = 100% 采纳 `ggo_smoke_call` 与 `ggo_trace_inspect`），`smoke_call_success_rate = 0.52`（`T11a` 8/8、`T13a` 5/5；`T11b` 预期 504、`T13b` 预期 404 不计 2xx）
  - **天花板/地板饱和披露**：`pass_at_1` 为 `1.0`（105/105）vs `1.0`（105/105），`rework_rate` 为 `0.0`（0/105）vs `0.0`（0/105）。按未修改的严格不等式门禁（`on > off` / `on < off`），`summarize.py --require-gates` 诚实输出 `ROI: FAIL`（非回归，属强模型在既有题集上的天花板/地板饱和；保留 `evals/paired.py` 严格门禁不削弱）。

| 文件 | 摘要（SHA-256 前 16 位） |
|---|---|
| `docs/core-api-spec.md` | `253f7853864eff2e` |
| `evals/isolation.py` | `9b392fdb00054fe8` |
| `evals/isolation_test.py` | `3ab9172dd73e20d3` |
| `evals/runner.py` | `158277429c562448` |
| `evals/runner_test.py` | `d8ad1011bc5ffc4e` |
| `evals/baseline-v3.md` | `fde3b633ba4aea52` |
| `evals/tasks_v3.json` | `4576ce62b583282d` |
| `evals/summarize.py` | `25048b734ca3557f` |
| `evals/paired.py` | `9098e1e05cd16d3e` |
