# 在 Temporal 和 Restate 中传递调用身份

以发送订单回执为例，工作流要知道谁发起了请求、操作属于哪个租户，以及如何关联追踪记录和重复请求。使用 [WorkflowEnvelope](../../examples/recipes/contract/workflow.go) 保存最小快照。业务包只依赖 Go 类型，Temporal 和 Restate 各自使用原生 SDK。

## 在可信入口创建快照

请求通过认证后，从已验证的 Principal 读取身份。调用 [prepareWorkflow](../../examples/recipes/envelope.go) 时只传入 W3C `traceparent` 和业务幂等键。以下示例中，租户是 `north`，主体是 `alice`。

```go
ctx, err := prepareWorkflow(r.Context(), r.Header.Get("Traceparent"),
    "north.alice.receipt-1")
if err != nil {
    return err
}
```

示例要求幂等键由 `租户.主体.操作编号` 组成，重试时沿用同一编号。各段及角色名只允许 1 至 128 个 ASCII 字母、数字、下划线和连字符，最多保存 32 个角色。租户冲突、追踪 ID 冲突、格式错误或没有可信身份时拒绝提交。生产入口应从服务端确定租户和主体，并验证操作编号属于该用户。

| 业务字段 | Temporal Header | Restate |
|---|---|---|
| `Subject`、`Roles` | `ggo-principal` 只编码这两个字段 | 请求体中的快照 |
| `Tenant` | `ggo-tenant` | 请求体中的租户 |
| `TraceParent` | `traceparent` | 请求体与原始调用头 `traceparent` |
| `IdempotencyKey` | `Idempotency-Key` | 请求体与 `restate.WithIdempotencyKey` |

禁止复制原始 Bearer Token、Cookie、完整 HTTP 头、Claims、权限表或未经清理的错误。只允许受控的内部调用方提交身份快照，限制 Temporal 命名空间和 Restate Ingress 的写权限。快照会随工作流持久保存。执行敏感副作用前应查询当前授权，撤权后拒绝执行。

## Temporal

[Temporal 配方](../../examples/recipes/temporal.go) 使用 Go SDK v1.53.0 的 `workflow.ContextPropagator`。启动工作流的 Client 以及 Worker 使用的 Client 都应注册同一种传播器。

```go
opts := client.Options{
    ContextPropagators: []workflow.ContextPropagator{propagator{}},
}
```

将上面的选项与实际的服务地址、命名空间和认证配置一并传给 `client.DialContext`。调用 `ExecuteWorkflow` 时使用入口返回的 `ctx`。传播器按固定字段顺序编码，`ExtractToWorkflow` 将已校验快照放入 `workflow.Context`，`InjectFromWorkflow` 传给 Activity，`Extract` 再恢复 `contract.PrincipalFromContext`、`TenantFromContext` 和 `TraceIDFromContext`。任一必需头缺失或非法都会中止传播。

将 I/O 放在 Activity 中，设置执行时限和有界重试策略。Activity 通过 `activityError` 返回错误，使用错误类型的固定公开代码，避免动态消息和错误链进入历史。工作流重放时不能重新读取实时权限，实际授权检查应放在执行操作的 Activity 内。

## Restate

[Restate 配方](../../examples/recipes/restate.go) 使用 Go SDK v1.2.1。区分两个入口。

- 业务调用方通过 `ingress.NewClient` 连接 Restate Ingress，调用 `submitReceipt(ctx, c)`。SDK 向 `/Receipts/Send` 发送受控快照及幂等键和追踪头，单次请求上限为 5 秒。
- Restate 运行时通过 `/restate/discover` 和 `/restate/invoke/Receipts/Send` 调用 gGo 服务。使用 `httpx.WithAuthVerifier` 配置可信运行时身份校验，调用 `mountRestate(s, authorizeAndSend)` 后再 `s.Build()`。挂载使用 `s.Mount("/restate/", mounted, httpx.RequireAuth())`。只有专用服务身份 `restate-runtime` 能通过第二层检查，该标识必须在身份系统中保留给运行时。

示例使用受保护的内部链路，由外层认证器验证服务身份，SDK 自身未设置请求签名密钥。生产部署应限制网络访问，并使用独立服务凭据或经过验证的 mTLS 身份。需要 Restate 原生签名时，在创建处理器前配置 `WithIdentityV1` 并核对签名路径。示例在前缀剥离后同步更新 `RequestURI`，从交给 SDK 的请求副本中移除认证头和 Cookie，使用 `Bidirectional(false)` 兼容普通 HTTP 请求响应。

处理器校验原始请求的幂等键与追踪头是否和快照一致。副作用放进 `restate.Run`，使用传入的 `RunContext` 还原身份、检查当前权限、按业务键去重。每次执行最长 5 秒，最多尝试 3 次，重试总时长上限为 30 秒。

## 错误与验证

| `contract.Error` 分类 | Temporal | Restate |
|---|---|---|
| InvalidArgument、Unauthenticated、Forbidden、NotFound、Conflict | `NewNonRetryableApplicationError` | `ToTerminalError` 与对应 HTTP 状态 |
| Unavailable、RateLimited、Internal | `NewApplicationError` | `ToRetryableError` 与对应 HTTP 状态 |

从仓库根目录运行以下命令。测试使用 Temporal 官方内存测试环境，实际执行 Workflow 和 Activity。Restate 测试使用官方 HTTP 处理器、连接本地测试服务器的 Ingress Client，以及 SDK 的可模拟上下文验证 `Run` 边界。它不启动外部工作流集群。

```bash
cd examples/recipes
go test -race -count=1 -v -run '^Test(Workflow|Temporal|Restate)' ./...
```

[传播和错误测试](../../examples/recipes/workflow_test.go) 会检查登录用户访问运行时发现页返回 403、未认证请求返回 401、专用服务身份返回 200。[副作用测试](../../examples/recipes/restate_test.go) 检查上下文恢复以及输入不一致时不会执行回执操作。
