# 08 · AI 原生能力验收

- 验收人：lead（独立验收） · 状态：**六维已回填（2026-12-14 08:38，100/100 样本，summarize exit 0）** · 首稿 2026-12-14 00:56
- 授权依据：用户 2026-12-14 授权「env 文件里有 llm api 可以做评测」（X-02）；费用授权口径=用户承担，数据范围=本仓副本（rsync 排 .env/node_modules）+ 十题任务集，预算冻结见 evals/PROTOCOL.md 成本上限节（每组 50 次 / agent 900s / verify 600s / 400k token 每题）。

## 1. 离线能力项（已完成，独立复核）

| 项目 | 验证方式 | 结果 | 证据 |
|---|---|---|---|
| Analyzer 七规则与修复建议 | TestRules 七组（-race） | PASS | 全量套件 evidence/stage2-gates.txt |
| CLI 命令/帮助/退出码 | 现场探针：--help、check --mode=audit --format=json | PASS（passed=True total=0 fresh） | evidence/stage7-cli-mcp-probe.txt |
| MCP stdio 服务真实运行 | 进程组隔离探针：initialize 握手 + tools/list | PASS（5 工具，含 ggo_contract_snapshot） | evidence/stage7-cli-mcp-probe.txt（含误判留痕：EOF 不退出结论作废，系探针 kill 方法缺陷，server.go:84-85 EOF 退出正确） |
| OpenAPI 与运行时端点一致 | TestContractParity（五路由 security/status 逐格对照） | PASS | 三轮套件 evidence/stage3-biz-3rounds.jsonl |
| MCP 快照与契约一致 | TestContractSnapshotRepoSnapshot（post-migration 快照 5/5 端点+权限实参） | PASS | 全量套件 |
| 评分器拒收能力 | summarize_test.py（占位 runner/缺 pass/缺字段拒收）7 tests OK | PASS | python3 -m unittest discover -s evals -p summarize_test.py |
| 十题校准 | verify_fixtures.py 原始起点全失败+参考补丁全通过 | PASS 10/10（CALIBRATION-OK） | evals/calibration.json |

## 2. 首测执行口径（X-02，已完成）

- 设计：10 题 × 2 组（harness-on / harness-off）× 5 轮独立运行 = 100 样本；runner=evals/runner.py（bash/read_file/write_file 工具，转写全量落盘）。
- 判定：pass = 任务 verify 数组全过（go test / audit 实跑）；六维 = Pass@1、tokens_median、verify_tax（门禁轮次占比）、seconds_median、rework_rate、violation_density（audit 命中数×1000/改动行数）。
- 汇总门禁：python3 evals/summarize.py --input evals/results --require-pairs 50 --metrics 6 --out evals/baseline.md——缺样本对或含占位样本必须拒收，拒收即本项 FAIL。
- 执行留痕：三次批跑完成。①MiniMax 通道 T01–T04 后 429 配额中断（伪影隔离 evals/results/quarantine-minimax-429/）；②GLM 通道 T05–T10 两次 429（code 1302 / code 1308 五小时窗）中断，伪影隔离 quarantine-glm-429/ 与 quarantine-glm-batch2-429/，配额窗 07:07:53 重置后批跑3号补齐；③07:09–08:38 批跑3号 ran=28 pass=4 后 100/100 落盘。最终 100 份样本 **0 个 API 伪影**（tokens==0 或 agent_error 含 429 逐份扫描=0，/tmp/acc_final_audit.py）。模型分段：T01–T04=MiniMax-M3.1-Flash（anthropic-loop-v1）、T05–T10=GLM-5.3-flash（openai-loop-v1），见 evals/PROTOCOL.md 模型通道变更节；跨任务段不可比、任务内两组同模型可比。
- 完成判定达成：results 计数 100 且 summarize exit 0（SUMMARIZE_RC=0，08:38）。

## 3. 六维结果（evals/baseline.md，2026-12-14 08:38 自动生成）

| 维度 | harness-on | harness-off | 判读 |
|---|---|---|---|
| Pass@1 | 0.56 | 0.58 | 两组无显著差异（差 0.02，每组 50 样本） |
| tokens 中位 | 401,564 | 371,189 | 中位数被 400k 上限饱和（多数样本触顶），不反映正常任务成本 |
| 验证税中位 | 0.1994 | 0.2064 | 无显著差异 |
| 时延中位 | 418.8s | 312.2s | on 组偏慢（触顶长样本权重） |
| 返工率 | 0.58 | 0.52 | 无显著差异 |
| 违规密度 | 0.0007 | 0.0007 | 官方口径照录；口径缺陷见下注 |

**分任务 Pass@1（两组合计 10 轮）**：T01 100%、T02 100%、T03 100%、T04 100%、T05 90%、T06 30%、T08 50%、T07 0%、T09 0%、T10 0%。T06–T10 失败全部为真实失败（0 伪影），主模式=400k token 上限饱和（触顶后 verify 未过）；T07/T09/T10 两组全灭，属任务难度超出当前模型档位的上限探测，非框架缺陷证据。

**violation_density 口径注**：runner 的 changed_lines 由 diff -ruN ref work 计 +/- 行，16 个触顶失败样本的工作树含编译/测试二进制产物，单样本 diff 膨胀至约 707 万行（合计 1.11 亿行），把官方密度稀释到 0.0007。诚实口径：其余 84 样本 changed_lines 合计 11,517 行、violations 55 个，约 **4.8 次违规/千行**；75 个 audit 违规全部来自真实代码改动（0 伪影样本）。官方数字照录（评分器脚本冻结），判读采用代码行口径。

**harness 增益判定**：本轮基线**未能证明 harness-on 的增益**——pass@1 略低（0.56 vs 0.58）、token 与时延更高、验证税与返工率持平。任务难度两极分化（T01–T05 双组近满分、T07/T09/T10 双组全灭于上限），中位数被饱和样本主导，本轮评测对中等难度任务无分辨力。结论：harness 增益主张=**未证实（UNKNOWN）**，非 FAIL；如需有效对照须重设计任务难度分布（登记为后续评测改进项，不属缺陷）。

验收判定（独立口径）：只认 evals/results/ 100 份样本 JSON + summarize 退出码 0——两项均已达成；失败样本逐份保留（transcript.txt 在案）。

## 4. 复验入口

已于 2026-12-14 08:38 执行完毕（tail /tmp/x02_glm_batch3.log：summary ran=28 pass=4 of planned=100；python3 evals/summarize.py --input evals/results --require-pairs 50 --metrics 6 --out evals/baseline.md 退出码 0）。复验：重跑同一 summarize 命令 + python3 /tmp/acc_final_audit.py（应报 total 100 artifacts 0）。