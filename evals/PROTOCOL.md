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
| evals/verify_fixtures.py | 0b1d8f9146093fdf |
| evals/summarize.py | c8a1e829418b5b99 |
| evals/summarize_test.py | b6cb1b89caea2b91 |
| evals/README.md | a6839f8735cb3795 |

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
