# x04-mw-broker 组件兼容报告（NATS JetStream 消费侧中间件）

- 模块：`example.com/x04-compat/mw-broker`（第三方证据按 scripts/verify_compat.sh 口径；不在 github.com/ggo-framework/ 之下）
- 版本组合：gGo **v0.1.0**（replace 本地 checkout，module github.com/ggo-framework/ggo）· nats-server **2.10.29**（docker.io/library/nats:2.10-alpine，-js，127.0.0.1:14222）· nats.go 客户端 **v1.46.0** · Go **go1.27.3 darwin/arm64**
- 判定依据：docs/ecosystem-reuse.md F（第三方中间件四类行为）；docs/roadmap-phase-6.md 阶段验收
- 适用范围：仅本版本组合；升级任一组件须重跑本合同

## 执行命令与结果

```
go test -json -race -count=3 -timeout 300s .   # 2026-12-14
```

- 退出码 0；pass 动作 **16** = 15 个用例 pass（TestBrokerContract 父 + auth_reject/cancel_propagation/error_recorded_once/response_status 四子测试 ×3 轮）+ 1 个包级 pass；fail 动作 **0**。
- 原始 JSONL：`contract-count3.jsonl`（同目录）。

## 四类行为判定

| 检查 | 行为证据（全部 3 轮通过） |
|---|---|
| auth_reject | `AuthGate("order:create")`：缺 `x-demo-perm` 头 → `core.KindUnauthenticated`（AUTH_REQUIRED），处理器 0 调用；含要求权限 CSV → 放行恰一次 |
| cancel_propagation | `CancelAware`：处理中 ctx cancel → 中间件不吞错，映射 `KindUnavailable/MW_CANCELED`（与 ggo「取消/超时映射 Unavailable」口径一致），2s 内返回 |
| error_recorded_once | `ErrorRecorder`：同一 delivery id 投递 5 次，错误每次向调用方返回，但 `Count()`=1（同 ID once-guard）；`Rec` 每次投递都通知（5 次）——计数语义与通知语义分离，测试断言两者 |
| response_status | `StatusFor`：KindUnauthenticated→401、Forbidden→403、NotFound→404、Conflict→409、InvalidArgument→422、Unavailable/RateLimited→503、Internal→500；非 core 错误→500 |

## 失败样本与回退方式

- 未发现失败样本（3 轮全过）。回退：中间件为旁路包装，移除 Middleware 链即回到裸 Handler；未提交消息保留在 JetStream（AckPolicy 显式），不产生静默重执行。