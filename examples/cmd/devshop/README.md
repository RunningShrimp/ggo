# 双服务本地追踪

在仓库根目录确认 rootless Podman 已启动。以下命令会按 `ggo.dev.yaml` 拉取锁定版本的 PostgreSQL 和 Aspire，编译并运行两个独立的 Go 进程。

```sh
go build -o ./ggo ./cmd/ggo
./ggo dev
```

另开终端，在仓库根目录执行

```sh
./ggo dev status --format=json
python3 scripts/dev_smoke.py ./ggo
```

脚本通过 stdio MCP 调用 `ggo_smoke_call`。它向订单服务的 `127.0.0.1:28080/v1/orders` 提交 2 件 shrimp，订单服务向 `127.0.0.1:28081/v1/stock` 查询库存。库存服务通过 PostgreSQL 执行只读查询，示例不会写订单或扣库存。成功时返回 HTTP 201。

脚本为当前客户端设置 `GGO_DEV_ADMIN_ADDR=127.0.0.1:19091` 和 `GGO_DEV_TRACE_PEERS=http://127.0.0.1:19092`，逐个用 `ggo_trace_inspect` 验证三个 Span 的父子关系。打开 [Aspire 跟踪页](http://127.0.0.1:18888/traces)，等待数秒后按脚本打印的 Trace ID 查看两个服务。面板和调试端点仅限本机开发。示例使用 OTLP/HTTP 4318，gRPC 客户端可用 4317。

`Ctrl+C` 停止本地服务并保留容器供重启复用。`./ggo dev down` 停止服务并移除本项目管理的容器。开发用数据库密码默认随机生成，也可通过环境变量或根目录 `.env` 中的 `GGO_DEV_PG_PASSWORD` 设置。
