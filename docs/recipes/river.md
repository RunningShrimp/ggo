# 同一笔 PostgreSQL 事务里保存订单并入队 River

订单提交后需要发送回执时，让订单行和 River 任务共用一个 `pgx.Tx`。数据库提交前，另一个连接看不到任务。回滚时两条记录一起消失。邮件服务仍可能重复收到请求，发送端应按租户、订单和动作去重。

[配方源码](../../examples/recipes/river.go) 使用 River v0.51.3 和 pgx v5。[集成测试](../../examples/recipes/river_test.go) 包含建表、迁移、提交、回滚、消费和停机的完整装配。依赖保留在 `examples/recipes` 独立模块。

## 建表与装配

1. 为订单表建立 `PRIMARY KEY (tenant, id)`。用 `riverpgxv5.New(pool)` 创建驱动，在部署步骤中用 `rivermigrate.New` 和 `Migrate(ctx, rivermigrate.DirectionUp, nil)` 执行 River 迁移。业务 SQL 的搜索路径与 River 的 `Schema` 配置应指向同一套表。
2. 将同一个池交给 `pgxdata.New(pgxdata.WithPool(pool))` 和 River 驱动。让 gGo Host 管理这个 Manager，最后由 `Manager.OnStop` 关池。
3. 用 `river.NewWorkers`、`river.AddWorker` 和 `river.WorkFunc` 注册消费函数。设置队列的 `MaxWorkers`、任务超时与 `SoftStopTimeout`。测试设置一个消费者，软停机预算为 10 秒。
4. 在已鉴权的请求入口调用 [prepareWorkflow](../../examples/recipes/envelope.go)，传入经过校验的 W3C `traceparent` 与租户作用域内的幂等键。调用 `placeOrder` 时传入返回的上下文。

## 写入边界

下面的事务片段来自配方。调用方已有 `ctx`、`m`、`c` 和校验后的 `args`，分别对应请求上下文、Manager、`*river.Client[pgx.Tx]` 和 `sendReceiptArgs`。

```go
return m.WithinTx(ctx, func(txCtx context.Context) error {
    tx, ok, err := m.TxFromContext(txCtx)
    if err != nil {
        return err
    }
    if !ok {
        return errors.New("active pgx transaction required")
    }
    if _, err := tx.Exec(txCtx, "INSERT INTO orders(tenant,id) VALUES($1,$2)",
        args.Tenant, args.OrderID); err != nil {
        return err
    }
    _, err = c.InsertTx(txCtx, tx, args, nil)
    return err
})
```

必须用管理该事务的 Manager 提取事务。跨池会得到 `pgxdata.ErrWrongPool`。入队失败向外返回错误，交由最外层 `WithinTx` 回滚。任务参数只保留订单 ID、租户与 `TraceParent`。消费者完成鉴权和幂等检查后再执行对外调用。

`GGO012` 识别 River 的 `InsertTx`。普通 `Insert` 会另取连接。涉及其他数据库或消息代理时，将投递意图写进同库 Outbox。事务内发 HTTP 或 RPC 请求会触发 `GGO011`。

## 生命周期

将 `riverTransport(c)` 返回的 Worker 交给 `host.WithTransports`，并通过 `host.WithComponents(m)` 注册 Manager。River 的 `Start` 启动后台消费后立即返回，所以 `WithWorkerRun` 中还要等待停止信号或 `client.Stopped()`。配方以 14 秒为 `Stop` 上限，在 15 秒的 `host.WithDrainTimeout` 内给 Host 留出收尾时间。业务 Worker 应响应任务上下文取消，Host 的共享停机预算也要覆盖排空和关池。

## 验证

以下脚本在仓库根目录执行，使用 rootless Podman 和随机本地端口。测试会创建独立 schema，结束时删除它。临时数据库只绑定本机地址。

```bash
set -eu
test "$(podman info --format '{{.Host.Security.Rootless}}')" = true
export POSTGRES_PASSWORD="$(openssl rand -hex 16)"
cid=$(podman run -d --rm -p 127.0.0.1::5432 -e POSTGRES_PASSWORD docker.io/library/postgres:16-alpine)
trap 'podman rm -f "$cid" >/dev/null' EXIT
for i in {1..100}; do
    if podman exec "$cid" pg_isready -q -h 127.0.0.1 -U postgres; then break; fi
    sleep 0.2
done
addr=$(podman port "$cid" 5432/tcp | head -1)
cd examples/recipes
GGO_RECIPE_POSTGRES_DSN="postgres://postgres:$POSTGRES_PASSWORD@$addr/postgres?sslmode=disable" \
    go test -race -count=1 -v -run '^TestRiver_' ./...
```

成功时 `TestRiver_PostgresCommitRollbackAndDrain` 会确认未提交时两张表对其他连接均不可见，回滚后均为空，提交后各有一行，Worker 只消费已提交订单。如果已有专用测试库，可以直接设置 `GGO_RECIPE_POSTGRES_DSN`。账号需要创建和删除测试 schema 的权限。
