# aiobs

`github.com/RunningShrimp/ggo/contrib/ai` 在调用方已有的模型客户端旁记录用量，并把解码后的事件交给 `httpx.WriteSSE`。模块不依赖具体模型厂商。业务负责鉴权、构造请求、解析厂商协议和读取计费数据。

## 如何接入

把已有的 OTel Provider 显式传给 `NewInstrumentor`。未配置的信号使用空实现，不查找全局实例。调用方负责 Provider 的刷新和关闭。

- 普通请求完成后调用一次 `RecordUsage(ctx, usage, err)`，填入厂商返回的输入和输出 token 数、耗时等数据。
- 流式请求使用 `StreamToSSE(ctx, w, model, open)`。桥接器会自行记录一次逻辑操作，避免再对同一请求调用 `RecordUsage`。
- [可执行示例](example_test.go) 使用一个已解码事件展示帧格式。[流式测试](stream_test.go) 中的 `TestAIStreamToSSEFlushCancelsLiveProviderHTTP` 展示如何将上游上下文传给 HTTP 客户端。

```sh
cd contrib/ai
go test -race -count=1 -v -run 'ExampleInstrumentor|TestAI' ./...
```

## 流式调用约定

1. 在 `open` 内用传入的上下文创建上游请求，例如 `http.NewRequestWithContext(up, ...)`。每次尝试使用独立上下文。生产者应限制单帧大小和队列容量，发送时监听 `up.Done()`，在退出时关闭响应体和自身的事件通道。
2. 只有打开流失败且错误实现 `HTTPStatus() int` 并返回 429 才会重试。可以直接返回 `contract.KindRateLimited` 对应的 `*contract.Error`。默认重试两次，`WithMaxRetries` 接受 0 至 5。首次等待 100 毫秒，之后每次加倍。每次等待都响应取消。成功打开后，不会重新发送请求或重放已输出的帧。
3. 首帧预算为 30 秒，包含打开和重试时间。调用方更短的截止时间优先。首帧开始写入后解除首帧限制，请用请求上下文控制整个流的总时长。同步的 `open` 和生产者都应响应取消。Go 无法强行停止忽略上下文的第三方方法。
4. 读到通道关闭、请求取消、写入或刷新失败时，桥接器取消上游上下文。可选的用量快照函数只读取最终尝试，须能在取消后立即安全调用。若生产者仍在收尾，应使用同步保护。调用方持有只读通道时不能替生产者关闭它。上游中断后的实际计费以供应商记录为准。
5. 流式操作总耗时由桥接器测量。快照传入的正值 `TTFT` 优先，否则使用首次尝试至首个 SSE 帧开始写入的时长。心跳也会形成帧，若厂商先发送心跳，请提供实际首个 token 的时间。快照中的 `Retries429` 应仅包含厂商客户端内部的额外重试。

## 遥测与隐私

| 指标 | 含义 |
|---|---|
| `gen_ai.client.token.usage` | 按 `gen_ai.token.type` 区分 input、output 的直方图 |
| `gen_ai.client.operation.duration` | 操作耗时，单位秒 |
| `gen_ai.client.time_to_first_token` | 首个 token 的等待时间，单位秒 |
| `gen_ai.client.retries_429` | 实际发生的 429 重试次数 |
| `gen_ai.client.cost.usd_micros` | 可选估算费用，单位为百万分之一美元 |

指标只使用稳定的系统、模型和 token 类型维度。调用方应从受控配置中选择 `System` 和 `Model`。可通过 `WithCostEstimator` 注入并发安全的本地计价函数，模型单价由业务维护。指标不会将模型价格换算成实际账单。

默认不采集 Prompt 或 Completion，桥接器不会从 SSE 内容拼接原文。只有启用 `WithCapturePrompts(true)` 且调用方显式填写 `Usage.Prompt` 或 `Usage.Completion` 时，Span 才会分别记录最多 1024 字节的有效 UTF-8 内容。启用前由业务完成脱敏并检查导出目标。两个字段均排除在 JSON 序列化和指标之外。Span 错误状态只含固定摘要，流式错误保留 `errors.Is` 与 `errors.As` 分类能力。底层错误可能包含服务商返回的请求内容，避免将解包后的原始错误直接写入日志。
