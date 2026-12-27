# 运行时 MCP 工具

模块路径为 `github.com/RunningShrimp/ggo/contrib/mcp`，Go 包名为
`runtimemcp`。服务使用官方 Go SDK，支持 Streamable HTTP 和 stdio。

## 挂载

先在 `httpx.Server` 上注册强类型业务端点并显式声明策略。下面的 `srv`
已经配置校验器，`placeOrder` 为应用的强类型处理器。

```go
httpx.Post(srv, "/orders/{id}", placeOrder,
    httpx.RequirePerm("orders.write"),
    httpx.WithExposeMCPTool("place_order", "Submit one order"))

tools, err := runtimemcp.NewServer(
    runtimemcp.WithServer(srv),
    runtimemcp.WithName("orders"),
    runtimemcp.WithVersion("2.0.0"),
    runtimemcp.WithAgentCard(runtimemcp.AgentCardSpec{
        URL: "https://orders.example/mcp", Description: "Order service",
    }),
)
if err != nil {
    return err
}
srv.Mount("/mcp", tools.Handler(), httpx.RequireAuth())
srv.Raw("GET", "/.well-known/agent.json", tools.AgentCardHandler(), httpx.Public())
return srv.Build()
```

`NewServer` 只收录创建时已声明的工具，并一次生成参数 Schema 和可选的
Agent Card。挂载必须在 `Build` 前完成。检查卡片中的工具名、描述和 URL
是否适合公开，或按服务策略保护该路由。具名认证按声明的方案生成卡片，
未命名的校验器按框架默认的 HTTP Bearer 方案展示。

## 调用约定

- 工具参数是一个 JSON 对象。路径和查询字段使用各自标签中的名字，
  多值查询使用字符串数组。其余已声明的 JSON 字段进入请求体。
- 头字段只从传输层获取。自定义 `WithAuthExtractor` 时，由该函数提供
  凭证和业务头。另保留传输层的 traceparent、请求 ID 和幂等键。
  JSON-RPC 的 `_meta` 和参数中的用户、租户及角色字段都没有身份授予能力。
- `WithMiddlewares` 在认证前包装原始请求。需要已认证身份的限流、审计、
  追踪或幂等逻辑应在注册端点前配置于 HTTP 服务。
  每次调用由 `EndpointInvoker` 执行端点认证、权限检查、绑定与校验。
- 单次工具参数默认上限 256 KiB，协议帧额外预留 16 KiB。
  默认调用超时为 30 秒。业务处理器和外部任务桥应尊重传入的上下文。
  失败结果设置 `isError`，HTTP 状态码见 `structuredContent.status`。
- 需要异步执行时，在业务处理器内调用应用提供的 `TaskBridge.Submit`，
  用已认证的上下文把任务交给既有队列或工作流引擎。适配器不会独立提交任务。
- 本地进程可直接调用 `tools.RunStdio(ctx)`。标准输出仅用于协议帧。
  stdio 模式中凭证提取器收到的请求为 `nil`，可使用受信任的进程上下文。
  受保护工具仍需通过同一端点校验器。取消上下文或关闭输入会结束服务。

## 验证

从该模块目录运行 `go test -race -count=1 ./...`。测试通过官方客户端使用
真实的本地 HTTP 连接，并启动子进程验证 stdio 关闭。
