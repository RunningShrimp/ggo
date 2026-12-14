# orderkit 值班手册（B5）

配套：`deploy/orderkit/alerts.yml`（规则）、`deploy/orderkit/orderkit.yaml`（清单）。
指标来自 `kit/obs`，抓取点在管理面 `:9091`；业务端口不暴露 `/metrics`。

## 谁接警、谁能回退

| 项 | 约定 |
|---|---|
| 接警 | 值班人（`severity=page` 走电话/群告警，演练环境为本地 webhook） |
| 处置依据 | 本手册 + `docs/acceptance/round3/11-retest-plan.md` |
| 可回退 | 变更负责人；回退动作见 B4 清单，回退窗口内保留旧字段 |
| 停流权限 | 出现越权、泄密、重复扣款、已确认数据丢失或无法解释账差时立即停流，不等扩量结论 |

## 遥测中断

1. 确认 `up{job="orderkit-admin"}`、`absent(ggo_build_info)` 与业务探针同时异常。注意请求计数器惰性建序列，无流量时 `ggo_http_requests_total` 本来就不存在，不能拿它判遥测中断。
2. 遥测中断视同不可观测：**停止放量**，不得以「业务看起来正常」继续推进。
3. 依次核对：Pod 是否 Running、`:9091` 是否监听、`ORDERKIT_ADMIN_ADDR` 是否为 `0.0.0.0:9091`、网络策略是否放行抓取。
4. 恢复后核对 `ggo_build_info{service="orderkit"}` 的版本与制品摘要一致，再恢复流量。

## 错误率与延迟

1. 看 `ggo_http_requests_total{route,status_class}` 定位路径与类别，`ggo_http_request_duration_seconds` 看分布。
2. 5xx 占比 >0.5% 或 p99 >1s 连续两个 5 分钟窗口：按 `docs/production-acceptance.md` 的性能回退线执行，单窗口越线先暂停。
3. 背压（`503 BACKPRESSURE`）来自有界队列满，先看队列容量与下游耗时，不要直接放大并发。

## 已知缺口

- `kit/jobs` 未导出队列深度/在飞数，队列水位目前只能靠 `ggo_http_inflight_requests` 与背压计数间接判断。
- 租户隔离告警依赖业务侧指标，本示例是单租户。
