# 04 · 业务正确性与对抗验收（阶段 3）

- 全部结果为本验收会话新鲜执行（2026-12-14 00:41–00:45，评测批跑并行期间；功能判定不受 CPU 争用影响）。
- 证据：evidence/stage3-biz-3rounds.jsonl（三轮套件完整 go test -json 输出）、evidence/stage3-mutation-probe.txt（变异探测）。

## 3.1 关键行为三轮连续复验（-race -count=3）

`go test -json -race -count=3 ./kit/data ./examples/ruoyi ./examples/order ./cmd/ggo -run "^(PanicCleanup|TxPanicRollback|AuthorizationMatrix|OrderTransitions|OrderCompetingWrites|DiagnosticContract)$"`

| 项 | 覆盖 | 结果 |
|---|---|---|
| 事务 panic 清理（P5-01 回归） | 三轮均保留 panic 原值、取消前连接归还、真实 SQLite 无残留 | **PASS**（kit/data + ruoyi 真库，各 ×3） |
| 权限矩阵 20 场景 ×3 | 匿名 401 / alice 无权 create 403 / alice 全链 201→200 / bob 越权 get/pay/cancel 403 | **PASS**（60/60 格） |
| 订单状态迁移 6 场景 ×3 | pending→pay/cancel 200；paid/cancelled 出发四格 409+ORDER_STATE_INVALID+终态保持 | **PASS**（18/18 格） |
| 同订单并发支付/取消 ×3 | 每轮 100 次并发，每次恰一 200 一 409，败者报 ORDER_STATE_INVALID，终态=胜者 | **PASS**（300 轮竞争） |
| 诊断建议契约 ×3 | GGO002/GGO004 修复建议、退出码 0/1/2 | **PASS** |

**汇总：96 个测试事件 pass / 0 fail / 0 skip；4 包全部 ok。**

## 3.2 副作用与终态核对（非仅 HTTP 状态码）

- 矩阵拒绝格复查 `repo.Len()==1` 且订单仍 pending；成功格断言 status JSONPath；竞争测试断言 `repo.Len()==100` 且每单终态与胜者一致（测试内置于 authorization_matrix_test.go / state_invariants_test.go）。
- 事务测试直接断言连接归还（db.Stats().InUse==0）与真实库行数（不复用内存桩的测试路径）。
- 取消后不再写入：cancel 场景第三步（再取消 409 + 终态 cancelled + 订单数不变），见 P6-01 冻结表（TestReplay 随全量套件 PASS）。

## 3.3 独立对抗负例（本验收自行构造的变异探测）

- 方法：rsync 仓库副本到 /tmp/acc-mut（隔离，不触碰候选树），将 `examples/order/service.go` 所有权判定 `return o.OwnerID == p.Subject || p.HasPerm(PermAdmin)` 变异为 `return true`，重跑权限矩阵。
- 结果：**TestAuthorizationMatrix rc=1，恰好 3 格失败 = bob-full/get、bob-full/pay、bob-full/cancel**（越权读/支付/取消全部被抓住，且无误报其它格）。evidence/stage3-mutation-probe.txt。
- 结论：矩阵测试对所有权绕过有真实检出力（非恒过测试）。
- 历史先例（开发期，参考）：P6-01 侧 legacy 取消 409→400 变异被 TestReplay 精确捕获。

## 3.4 其余对抗项

| 项 | 状态 |
|---|---|
| 匿名/缺权/非本人/参数非法 | 矩阵 + TestReplay 六场景覆盖（全量套件 PASS） |
| 权限变化后回归 | 矩阵含 admin perm 边界与 bob 无权链 |
| 重复请求幂等 | 业务层无幂等承诺（order 示例无 IdempotencyKey 语义）；kit/jobs 幂等键仅透传——**声明范围外，N/A**（真实代理语义 UNKNOWN，见 07） |
| 请求取消/超时/队列满/下游故障 | TestFailureReplay 15 场景（全量套件 PASS，见 07） |
| 业务写成功但响应失败 | 本地替身口径在故障回放覆盖；真实网络分区 UNKNOWN |
| 启动失败资源回收/停机恢复 | strict auth 拒启（负例）、OnStop 排空回归（全量 PASS）；真实进程级灾难恢复 UNKNOWN（见 09） |

## 3.5 判定

本地可执行对抗验收：**PASS**（含独立变异探测证明测试有效性）。真实环境类（幂等投递、网络分区、灾难恢复）：UNKNOWN → 07/09。