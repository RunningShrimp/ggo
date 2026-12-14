# orderkit 部署说明

- 认证：只用 JWT。`examples/order/main.go` 的 `X-Demo-User`/`X-Demo-Perms` 演示头不在本清单内，也不会被 orderkit 接受（`TestExposureDemoHeaderRejected`）。
- 密钥：`kubectl create secret generic orderkit-jwt --from-literal=hmacSecret='<至少 16 字节>'`。
- 端口：Service 只暴露业务端口 :8080；管理面 :9091 只给 Prometheus 抓取与探针，不入 Service。`/docs`、`/metrics`、`/debug/pprof/` 都不在业务入口（`TestExposure`）。
- 告警：规则 `alerts.yml`（5xx 占比 >0.5%、p99 >1s、抓取失败、指标消失），值班处置见 `runbook.md`；送达演练 `scripts/drill_b5_alerts.sh`。
- 规则单测：`podman run --rm --entrypoint promtool -v "$PWD/deploy/orderkit:/rules:ro" prom/prometheus:v2.55.1 test rules /rules/alerts_test.yml`。
- 探针：`/healthz`、`/readyz`。
- 镜像：清单中的 `example.com/orderkit:0.2.0` 是占位，由 `examples/orderkit` 构建后替换。
- ASVS 适用条款见 `docs/security/asvs-applicable.md`；真实 TLS、网关与密钥托管由部署方验证。
