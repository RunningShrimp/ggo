# 04 · 业务正确性（R2 阶段 3）

## 业务三轮套件（与 R1 同口径复跑）

命令（真实测试名，R1 报告中的正则系省写转记，以本条为准）：

```
go test -json -race -count=3 ./kit/data ./examples/ruoyi ./examples/order ./cmd/ggo \
  -run '^(TestPanicCleanup|TestTxPanicRollback|TestAuthorizationMatrix|TestOrderTransitions|TestOrderCompetingWrites|TestDiagnosticContract)$'
```

**结果：96 pass / 0 fail / 0 skip，rc=0**（evidence/r2-stage3-biz-3rounds.jsonl）——与 R1 完全一致（96/0/0）。

> 方法留痕：照抄 R1 报告正则（无 Test 前缀省写）首次运行得 no tests to run；`go test -list` 核名后以全名重跑。教训：引用历史报告命令前先核函数名。

## 变异探测（矩阵检出力，隔离副本）

- 方法：`git archive HEAD` 展开至 /tmp/acc-mut-r2（不触碰工作树），将 `examples/order/service.go:53` 的所有权判定 `return o.OwnerID == p.Subject || p.HasPerm(PermAdmin)` 替换为 `return true`（完全绕过所有权校验）。
- 结果：`TestAuthorizationMatrix` rc=1，**恰好 3 格失败**：bob-full/get、bob-full/pay、bob-full/cancel；其余格子不受扰动（evidence/r2-stage3-mutation-probe.txt）。
- 结论：鉴权矩阵测试对所有权绕过类缺陷有真实检出力，无放大、无漏报。

## 与 R1 差异

- R1 同套件 96/0/0 + 同变异 3 格失败；R2 在 D-SEC-02 修复（secret.go 新增）与 X-07 v2 改动之后的树上复现同等结果，业务正确性无回归。
