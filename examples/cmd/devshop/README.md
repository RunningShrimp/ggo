# 双服务本地追踪

在仓库根目录确认 rootless Podman 已启动。通过 `make dev-up`（即 `podman compose -f compose.yaml up -d`）管理本地依赖容器（锁定版本的 PostgreSQL 与 Aspire 9.5 OTLP 面板），Go 业务进程由用户在终端单独启动。

```sh
export GGO_DEV_PG_PASSWORD='change-me-local'
make dev-up
podman compose -f compose.yaml ps
```

依赖就绪后，在两个终端分别启动库存与订单服务（仅绑定本机 loopback，订单查询只读库存、不会写订单或扣库存）：

```sh
# 终端 1：inventory-svc
cd examples && \
  OTEL_SERVICE_NAME=inventory-svc \
  OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318 \
  GGO_DEV_HTTP_ADDR=127.0.0.1:28081 \
  GGO_DEV_ADMIN_ADDR=127.0.0.1:19092 \
  GGO_DEV_TRACE_INSPECT=1 \
  DATABASE_URL="postgres://ggo:${GGO_DEV_PG_PASSWORD}@127.0.0.1:15432/ggo_dev?sslmode=disable" \
  go run ./cmd/devshop

# 终端 2：order-svc
cd examples && \
  OTEL_SERVICE_NAME=order-svc \
  OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318 \
  GGO_DEV_HTTP_ADDR=127.0.0.1:28080 \
  GGO_DEV_ADMIN_ADDR=127.0.0.1:19091 \
  GGO_DEV_TRACE_INSPECT=1 \
  DATABASE_URL="postgres://ggo:${GGO_DEV_PG_PASSWORD}@127.0.0.1:15432/ggo_dev?sslmode=disable" \
  go run ./cmd/devshop
```

冒烟验证可向 `http://127.0.0.1:28080/v1/orders` 提交 `{"sku":"shrimp","quantity":2}`（成功返回 HTTP `201`），或在仓库根目录运行 `python3 scripts/dev_smoke.py ./ggo`（通过 stdio MCP 调用 `ggo_smoke_call`）。打开 [Aspire 跟踪页](http://127.0.0.1:18888/traces)，等待数秒后查看两个服务的跨进程链路（OTLP/HTTP `4318`、gRPC `4317`）。面板与调试端口仅限本机开发。

结束后执行 `make dev-down`（即 `podman compose -f compose.yaml down`）停止并移除本地依赖容器。
