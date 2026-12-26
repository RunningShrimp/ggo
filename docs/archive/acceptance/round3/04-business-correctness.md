# 04 · 业务正确性（R3 阶段 3）

## 三轮套件（与 R1/R2 同口径）

```bash
go test -json -race -count=3 ./kit/data ./examples/ruoyi ./examples/order ./cmd/ggo \
  -run '^(TestPanicCleanup|TestTxPanicRollback|TestAuthorizationMatrix|TestOrderTransitions|TestOrderCompetingWrites|TestDiagnosticContract)$'
```

**结果：96 pass / 0 fail / 0 skip，rc=0**（`evidence/r3-stage3-biz-3rounds.jsonl`）。与 R1、R2 完全一致。

覆盖内容：
- `TestAuthorizationMatrix`：4 身份（匿名 / alice-no-perm / alice-full / bob-full）× 5 操作（create/list/get/pay/cancel）= 20 格，每轮全过，×3。
- `TestOrderTransitions`：订单状态迁移 6 场景 ×3。
- `TestOrderCompetingWrites`：同单并发支付/取消竞争，每轮 100 次，各一成功一冲突。
- `TestPanicCleanup` / `TestTxPanicRollback`：事务 panic 后回滚、连接归还、原 panic 保留。
- `TestDiagnosticContract`：诊断输出契约与退出码。

## 测试有效性（独立变异探测）

方法：`git archive HEAD` 展开到 `/tmp/acc-mut-r3`（不触碰工作树），把 `examples/order/service.go:53` 的所有权判定

`return o.OwnerID == p.Subject || p.HasPerm(PermAdmin)` → `return true`

结果：`mut_rc=1`，**恰好 3 格失败**——`bob-full/get`、`bob-full/pay`、`bob-full/cancel`，其余 17 格不受扰动（`evidence/r3-stage3-mutation-probe.txt`）。

结论：鉴权矩阵对「所有权绕过」类缺陷有真实检出力，无漏报、无放大。测试不是空断言。

## 租户隔离与幂等（分布式侧复验，详见 07）

- `TestCacheContract`：两租户同号资源 50 轮交替读零串扰；100 次旧值回填不覆盖新值。
- `TestBrokerContract`：同 MsgId×100 + 同 event_id×100 重复投递，业务效果恰 1 次。
- `TestDistributedOrder`：两实例并发同一幂等请求 100 次 → 订单/逻辑事件/统计各 1。

以上均在本候选上重跑通过（`evidence/r3-stage6-x04-rerun.jsonl`）。

## 未覆盖

- 「业务写入成功但响应失败」的端到端对账：无该场景的独立断言 → UNKNOWN。
- 跨部门/跨租户的行级隔离在 ruoyi 管理端：仅单元/接口级，未做多租户真实数据面 → UNKNOWN。
