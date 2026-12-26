# Phase 6 收官与年度指标本地汇总

> 生成：2026-12-13 23:47 · lead（队列任务 P6-07 / H023）。
> 判定声明：本文件只汇总**本地可核验证据**。凡未获授权（X-01/X-02）或未发生的外部验证，一律标 NOT RUN / N/A；**本文件不宣称年度达标**。外部证据到达后按 §5 清单逐项更新。

## 1. 范围与恢复点

- 代码基线：提交 `6c0bd96` + 本会话工作树（未提交、未推送，遵会话约束）。
- 队列状态（docs/agent-queue.md）：Phase 5 P5-01–P5-17 全部 DONE；Phase 6 P6-01–P6-05 与 P6-07 DONE（H018–H023），P6-06 WAIT（X-01 未授权）；2026-12-13 用户五项裁决后 P6-08（V-3）、P6-09（JOBS-1）、P6-10（PERF-1 优化）、P6-11（U-P507-1 重测）全部 DONE（H024–H027）。授权范围内队列任务已清零。
- 本会话工具链：go1.27.3 darwin/arm64，Apple M4。
- 材料索引：docs/phase5-handoff.md（P5 六项验收+基准原值）、docs/api-freeze.md + docs/api-freeze/*.json（冻结快照）、docs/distributed-pilot-prep.md（分布式试点材料）、evals/（校准与协议）、scripts/（三校验器）、examples/migration/（行为等价回放）。

## 2. 原始门禁复查（最近一次全量，2026-12-13 23:55，P6-10 优化后终树）

| 门禁 | 结果 | 证据 |
|---|---|---|
| go build ./... | OK | 全仓编译通过 |
| go test -race -count=1 ./... | RC=0，16 ok / 0 FAIL | /tmp/p610-tests.txt |
| go vet ./... | OK | 无输出 |
| gofmt（CI 口径） | OK | 无差异文件 |
| ggo check --mode=audit --format=json | passed=true, total=0 | /tmp/p610-audit.json |
| AGENTS.md 三条依赖检查 | DEP1/DEP2/DEP3 全 OK | core 零三方依赖、kit 只依赖 core、harness 不漏 core |

- 覆盖率复查（23:54 实测，P6-10 优化后）：`go test -count=1 -cover ./core/...` → core 89.4% of statements。
- 退化登记：分配预算缺口见 §3 性能预算行与 U-P610-1；迁移前后对照已可判定 PASS（U-P507-1 于 P6-11 关闭）；无其他已知行为退化（契约一致性五测试含 ContractDelta 意外差异断言为 0）。

## 3. 年度第七节逐项汇总（docs/roadmap-2027.md:289-345）

### 3.1 采纳度（判断顺序第一位，全部未达标）

| 指标 | 基线 | 当前值 | 样本范围 | 未达原因 |
|---|---|---|---|---|
| GitHub stars ≥100 | N/A（B1 无远端） | N/A | 无 | 无公开远端仓库，未获公开授权 |
| module 下载末 90 天 ≥100 | N/A | N/A | 无 | 无代理统计渠道与代理名单 |
| 外部生产案例 ≥2 家 | 0 | **0**（校验器就绪：scripts/check_adopters.py + 24 夹具 + 16 格矩阵全过） | 无真实名册 | 无经同意的真实 adopters 记录；合成样本按规格明示不计数 |
| 迁移覆盖 ≥2 框架 | 0 条合格路径 | **0 条合格路径**（examples/migration 双侧回放就绪：TestReplay 12/12 + 变异探测捕获） | SYNTHETIC 样本，不构成外部验证 | 缺迁移指南、真实来源版本与脱敏外部框架样本（规格要求四要素同时具备） |
| 第三方中间件/插件 ≥2 | 0 | **0**（校验器就绪：scripts/verify_compat.sh） | 无真实第三方报告 | 无独立维护组件的可定位公开版本与测试报告 |

### 3.2 工程质量

| 指标 | 基线 | 当前值 | 样本范围 | 未达原因 / 说明 |
|---|---|---|---|---|
| 分布式联调组合 ≥1 | 0 套完整证据 | **0 套真实组合**（试点材料齐备：docs/distributed-pilot-prep.md 五组正反样本+铁律+拒收清单） | 无 | 无真实多副本环境授权；模拟/探针按规格不可替代 |
| 性能预算 6/6、场景 3/3 | 4/6、1/3 | **时间预算 3/3 + 分配预算 1/3（StaticRoute 3≤3）＝4/6 维持**，场景 1/3 维持。P6-10 优化后（10 轮中位数，check_perf 对照冻结基线 PASS）：BindRoute 1631.5→886.7ns / 1188→786B / 13→11 allocs；MiddlewareChain 8153.5→2947.5ns / 2460→1285B / 26→18；StaticRoute 335.6→248.4ns / 144B、3 allocs 持平。迁移对照 U-P507-1 关闭：重测可判定 PASS（比值 0.5435 / 0.3615 / 0.7402，分配不增） | core 三基准 ×10 轮（/tmp/p611/after10.txt，scripts/check_perf.py；基线中位数抄录于 docs/phase5-handoff.md §2） | 分配预算缺口：BindRoute 11>8、MiddlewareChain 18>15（U-P610-1：Go 1.27 json v2 内核+ServeMux+header map 的 stdlib 下限，AllocsPerRun 探针证明框架侧可省项已榨尽；自定义 JSON 引擎或改转义语义超范围，未立项；2026-12-14 用户裁决修订分配预算 BindRoute ≤11 / MiddlewareChain ≤18 并留痕 bench_test.go，缺口按新预算关闭）；OTel 实装证据仍缺 |
| core 语句覆盖 ≥90%，每次 ≥85% | 88.7% | **89.4%**（23:47 实测） | core 包独立计，不合并示例 | 每次 ≥85% **达标**；M12 ≥90% 未达（差 0.6pp） |
| 门禁全绿率末 90 天 ≥95% | 本地 1/1，CI N/A | **本地 1/1**（单候选 SHA 口径；末次全量 23:25 全绿） | 本会话全部任务均为同树增量，最终树一次全量门禁 | 无 CI 历史日志（B2），90 天窗口分母不足，保持 N/A |
| 契约一致性 100% | order OpenAPI 5/5、MCP 0/5、必需鉴权表达 0/5 | **试点快照口径 5/5 / 5/5 / 5/5**：pre 快照缺陷按决策 2 修正（P5-08 SecurityScheme fail-closed）；post 快照 docs/api-freeze/openapi-post-migration.json；TestContractParity 5/5 + 凭证真实性 401 证明；P5-09 修 MCP 路径前缀/权限实参/Raw/泛型/动态标注，ggo_contract_snapshot 5/5 无损；ContractDelta 意外差异 0 | examples/order 五路由 + cmd/ggo/mcp 五工具 | 全部为**试点快照**；无已发布样例，不构成已发布口径达标 |
| 发布节奏 ≥4 个 v0 标签 | 0 个本地标签 | **0**（校验器就绪：scripts/check_release_history.py；verify_release.sh rc=1 missing=7） | git tag --list v0.* = 空 | 无发布授权、CHANGELOG 与公开渠道；不为凑节奏空发版 |

### 3.3 AI 友好度六维（基线全 N/A，B9 已修校准层）

| 维度 | 基线 | 当前值 | 状态 |
|---|---|---|---|
| M1-2 校准（前置） | B9 缺陷 | **10/10 完成**（P5-15：十题原始起点全失败 + 参考补丁全通过 + 汇总器拒收占位/缺字段；evals/calibration.json） | DONE |
| Pass@1 / Token / 验证税 / 时延 / 返工率 / 违规密度 | 全 N/A | NOT RUN | X-01（100 次运行授权）与 X-02（费用上限）未获授权；决策 5 要求先另行确认模型、数据边界与费用 |

- 冻结协议与口径：evals/PROTOCOL.md（六脚本 SHA256 + 冻结工具集 + 六维样本契约）；首测命令骨架已在协议内，**现有脚本不支持完整 --out/--require-pairs 参数属已知缺口**，X-01 到位后先补齐再跑。

## 4. 未验证项与退化清单（交接必读）

| 编号 | 事项 | 位置 / 复现 | 影响 |
|---|---|---|---|
| U-P507-1（已关闭，P6-11/H027） | 迁移前后性能对照曾不可判定（base 噪声大）；P6-10 优化后 10 轮中位数重测翻为可判定 PASS（0.5435 / 0.3615 / 0.7402，分配不增） | /tmp/p611/after10.txt；scripts/check_perf.py base=/tmp/p5-06/base.txt RESULT PASS | 已关闭；结论已进 §3 性能行 |
| U-P507-2 | Map required 校验保留 reflect.NewAt（唯一反射残余，无稳定免除方案） | core/validator.go（switch Map 分支，注释已登记） | V-2 未 100% 去反射 |
| V-3（已裁决落地，P6-08/H024） | GGO003 扩展到模块内 _test.go + ggo:allow 行注释豁免（首例 kit/data/data_test.go:94），AGENTS.md 已登记裁决 | analyzer/rules.go + analyzer/run.go 第二遍 Tests:true 加载；TestRules/GGO003 四格夹具全过 | 已关闭 |
| JOBS-1（已修复，P6-09/H025） | OnStop 实现改为在 DrainTimeout 内排空已入队缓冲任务，注释与实现一致；回归 TestOnStopDrainsBufferedJobs（修复前 20 轮 drained 0/4）+ TestLoopCtxCancelStopsLoops | kit/jobs/jobs.go；kit/jobs -race ok | 已关闭 |
| PERF-1（P6-10 已优化，U-P610-1 已裁决关闭） | 优化后 13→11、26→18 allocs、8.15µs→2.95µs（时间预算全过）；2026-12-14 用户裁决修订分配预算 BindRoute ≤11 / MiddlewareChain ≤18（core/bench_test.go 注释留痕），新预算与 10 轮中位数吻合（11≤11、18≤18），修订后终树五门禁全绿 | /tmp/p610/after.txt、/tmp/p611/after10.txt、/tmp/p610b-tests.txt；U-P610-1 详见下行 | 已裁决关闭（H028） |
| U-P610-1 | 分配预算缺口根因=stdlib 下限：json v2 内核（Decoder+jsontext+JoinOptions+SetEscapeHTML options，~7 allocs）、ServeMux matchPath、header map 首插；框架侧 AllocsPerRun 探针：newRequestID 1、requestID ctx 包装 2、单值 query 0、encoder 3-4；Go 1.27 v1 Decoder/Encoder 无 Reset，池化不可行 | core/binder.go decodeJSON、core/app.go auth gate、core/context.go、core/bench_test.go 预算注释 | **已裁决关闭**（2026-12-14 00:10 用户对话框裁决「修订预算注释」）：接受 stdlib 下限，bench_test.go 分配预算 BindRoute ≤8→≤11、MiddlewareChain ≤15→≤18（原值与依据留痕注释内），时间预算维持原值，自定义 JSON 引擎未立项；H028 |
| X-01 | AI 首测 100 次运行未授权 | 决策 5 / evals/PROTOCOL.md | AI 六维全部 NOT RUN |
| X-02 | 成本上限数值未授权 | evals/PROTOCOL.md 成本节 | 禁实测，数值留白 |
| X-PUB | 发布授权（标签/CHANGELOG/远端公开）未获 | verify_release.sh missing=7 | 发布节奏、stars、下载量全部 N/A |

## 5. 外部证据清单（到达即可更新本汇总的前置条件）

1. **采纳度**：经同意的 adopters 名册（≥2 独立组织，字段按 scripts/check_adopters.py 八必填）→ 跑 `python3 scripts/check_adopters.py --min-orgs 2 --min-days 30`。
2. **中间件兼容**：≥2 独立第三方组件报告（record.json + 报告文件，四检查项全过）→ `bash scripts/verify_compat.sh "$REPORTS"`。
3. **发布**：≥4 个 v0 正式标签 + CHANGELOG + 安装/回放凭证 → `python3 scripts/check_release_history.py --months 12`。
4. **迁移覆盖**：真实外部框架样本（来源版本+脱敏+指南）→ 并入 examples/migration/ 双侧回放对照。
5. **分布式联调**：一次真实多副本组合按 docs/distributed-pilot-prep.md §3-§4 执行并留证据。
6. **AI 首测**：X-01 + X-02 授权后按 evals/PROTOCOL.md 补齐 run.sh/summarize.py 完整参数再跑 100 次。
7. **传播数据**：远端仓库公开后按月拉 stars / 代理下载统计。

## 6. 与既有材料的对应

- Phase 5 六项验收与基准原值：docs/phase5-handoff.md（§2 含六轮基准中位数与 U-P507-1 口径）。
- 契约冻结与 R3 对照：docs/api-freeze.md、docs/api-freeze/openapi-pre-migration.json（负例）、openapi-post-migration.json（试点现状）；差异断言见 TestContractDelta / TestContractDeltaRepoSnapshots。
- 行为等价与故障回放：examples/migration/（P6-01）、examples/order TestFailureReplay（P6-03）、analyzer TestChangeImpact（P6-02 R4）。
- 年度指标校验器：scripts/check_adopters.py / check_release_history.py / verify_compat.sh + scripts/testdata/metrics/（合成样本，README 声明非真实采纳）。
- 验收单：acceptance-record.md 保持生产判定 UNKNOWN 模板，生产验收（第三方）尚未开始，本会话仅按“可供料状态”交接。