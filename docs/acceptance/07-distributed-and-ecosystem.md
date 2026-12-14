# 07 · 生态兼容与分布式验收（阶段 6）

- 依据：docs/ecosystem-reuse.md、docs/distributed-ecosystem.md、docs/distributed-pilot-prep.md（P6-04 产物）。
- 关键边界（沿用 P5-14/B12 裁决）：本仓**无真实消息代理/共享缓存/RPC 下游/多副本环境**；所有分布式语义验证以本地故障注入与契约替身完成，真实环境项一律 UNKNOWN，不得以替身验证推广为生态兼容结论。

## 7.1 本地可执行项（新鲜复验）

| 项 | 命令/位置 | 结果 |
|---|---|---|
| 故障回放 15 次（超时/取消/panic/队列满/下游错） | TestFailureReplay（examples/orderkit，-count=3 在全量 -race 套件内） | **PASS**（evidence/stage2-race-full.txt） |
| 同事件 100 次只产生一次效果（业务去重语义） | P5-14 语义：内存 Worker 同键仍可处理两次→业务存储层去重单独验证；orderkit 故障回放内断言 | PASS（内存口径） |
| 迟到旧写 100 次不覆盖新值 | TestFailureReplay 场景（状态机 from→to 守卫 ORDER_STATE_INVALID） | PASS |
| 两租户/两身份隔离 | TestAuthorizationMatrix（非本人 403）+ ruoyi 租户维度 | PASS（阶段 3 三轮在途） |
| 事务六类行为（commit/error 回滚/panic 回滚/嵌套/连接归还/残留清零） | kit/data + ruoyi SQLite 真库（TestPanicCleanup/TestTxPanicRollback -count=3 在途） | 待三轮窗口（04 定稿） |
| 年度指标校验脚本矩阵（adopters/release/compat） | scripts/check_*.py + verify_compat.sh，as-of=2027-12-15 | **13/13 按设计语义正确**（3 正例 rc=0；9 负例 rc=1；adopters_bad_dup rc=0=文档化的「剔除不计数」语义）；evidence/stage7-metrics-matrix.txt。注意：正例夹具为 2027 年合成日期，以现实 as-of 运行会因「未来复核日期」被拒——属夹具时效性缺陷 D-ACC-03（P3，见 10），脚本行为本身正确 |

## 7.2 真实环境项（全部 UNKNOWN）

- 两个独立 API 实例 + 两个独立消费者 + 独立 RPC 下游 + 真实代理 + 真实共享缓存 + 真实持久化多副本：**UNKNOWN**（无环境、无授权，属 X-01/M9 生产条件）。
- 100 次幂等请求并发仅一次效果、重复投递零重复效果、缓存回填不覆盖新值、跨租户误读 0、节点故障恢复、写入丢失 0、未提交事务外部副作用 0：以 P6-03 本地故障回放给出**本地替身口径 PASS**，真实口径 UNKNOWN。
- 分布式联调组合 ≥1（年度指标）：基线 0，UNKNOWN（P6-04 只产出了接入前材料）。

## 7.3 判定

本地契约/故障模拟/替身验证：**PASS**（限声明范围）；真实分布式与生态组合实证：**UNKNOWN**。不将任何本地组合结果推广为生态兼容结论。