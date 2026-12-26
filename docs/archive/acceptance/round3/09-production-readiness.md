# 09 · 生产运维与灾备（R3 阶段 8）

## 本地可验证项

| 项 | 结论 | 证据 |
|---|---|---|
| 构建制品来源与完整性 | **PASS（本地）** | commit fafd081 + go1.27.5 + `-trimpath`；sha256 `22a17b34…`；`go version -m` 可读 path/mod/dep 校验和 |
| 模块校验 | **PASS** | `go mod verify` all modules verified |
| 启动/就绪/存活探针 | **PASS（本地）** | `TestReadyz`；`/readyz` 在 README 与示例中一致 |
| 优雅停机 | **PASS（本地）** | core run 测试；X-04 运维组断言 `app.Run` 5s 内返回 nil、gRPC GracefulStop |
| 迁移与兼容（单元级） | **PASS** | `examples/migration`、`examples/apimigration` 全过；试点用 `pg_advisory_lock` 串行化并发迁移 |
| 依赖不可用降级 | **PASS（本地）** | X-04 缓存组：`podman stop redis` → fallback/700，恢复后正常 |
| 单节点故障恢复 | **PASS（单机容器）** | NATS 重启 45s 内补投；切走一 API+一消费者后 105ms 处理完积压 |

## 必须真实环境才能判定的项

| 项 | 结论 | 缺什么 |
|---|---|---|
| 干净环境安装 | **FAIL** | `verify_release.sh v0.1.0` → `RESULT: FAIL (missing=1)`：`github.com/ggo-framework/ggo@v0.1.0` 不可下载（仓库在 RunningShrimp 名下） |
| 滚动升级 / 新旧版本共存 | **UNKNOWN** | 无真实双版本部署；迁移测试只到单元级 |
| 备份恢复与业务对账（RTO≤30min，RPO=0） | **UNKNOWN** | 无备份脚本、无恢复演练、无对账账本 |
| 监控告警与值班（≤5min 送达） | **部分 PASS（本地）** | 入口指标、告警规则、值班手册、三轮送达演练脚本已就绪（见下节）；真实送达与值班确认 **UNKNOWN**——告警栈构件因带宽未落地 |
| 版本回退（≤10min） | **UNKNOWN** | 无回退演练 |
| 灰度与流量切换 | **UNKNOWN** | 无真实流量、无放量窗口 |
| 追踪关联 10/10 | **PASS（试点内）** | X-04 运维组：traceparent→X-Trace-Id 10/10、order_events.trace_id 10/10、quote tracelog 10/10 |
| 生产连续稳定 30 天 | **UNKNOWN** | 无生产运行 |

## B5 告警与值班（2026-12-14，本地）

### 已落地

| 件 | 内容 | 验证 |
|---|---|---|
| 入口指标 | `ggo_http_requests_total`（method/route/status_class）、`ggo_http_request_duration_seconds`、`ggo_http_inflight_requests`、`ggo_build_info{service,version}` | `TestExposureEntryMetrics` |
| 管理面 | 独立 `:9091`，只放探针与 `/metrics`，不入 Service | `TestExposure`、`TestExposureAdminSide` |
| 告警规则 | `deploy/orderkit/alerts.yml`：5xx 占比 >0.5%（2m）、p99 >1s（5m）、抓取失败（`up==0`，1m）、指标消失（`absent()`，1m） | YAML 解析通过；阈值取自方案止损线 |
| 值班手册 | `deploy/orderkit/runbook.md`：接警人、停流权限、处置步骤、已知缺口 | 与规则一一对应 |
| 演练入口 | `scripts/drill_b5_alerts.sh`：真 Prometheus + Alertmanager → 本地 webhook，杀实例制造遥测中断，三轮计时，>300s、漏报或未解析即非零退出 | **已运行，三轮 PASS**（见下） |
| 规则单测 | `deploy/orderkit/alerts_test.yml`：4 条规则的正例与误报反例共 6 组（5xx 占比、p99、`up==0`、`absent`） | `promtool test rules` SUCCESS，证据 `evidence/r3-b5-rules-test.txt` |

### 送达演练（2026-12-14，本地真实告警栈）

栈：Prometheus v2.55.1 + Alertmanager v0.27.0（podman，镜像取自 `docker.m.daocloud.io`）→ 本地 webhook 接收端逐条记时间戳。
故障注入：杀掉 orderkit 进程，制造实例不可用 + 遥测中断。判据：每轮 `OrderkitDown` 与 `OrderkitTelemetryStale` 均 ≤300s 送达，且恢复后两条都解析。

| 轮 | 实例告警送达 | 遥测告警送达 | 实例解析 | 遥测解析 |
|---|---:|---:|:--:|:--:|
| 1 | 71.5s | 71.5s | ✓ | ✓ |
| 2 | 72.3s | 72.3s | ✓ | ✓ |
| 3 | 72.0s | 72.0s | ✓ | ✓ |

证据：`evidence/r3-b5-alerts.txt`（含 Alertmanager 投递原文，firing/resolved 各条时间戳）。结论按限值：**送达 ≤5min 三轮无漏报 → PASS（本地）**。

**演练中发现并修掉的两处自身缺陷**（都不是被测系统的问题，但不修就出假 PASS）：

1. 首版判据匹配「日志里第一条 firing」，第 2/3 轮命中的是第 1 轮旧记录，算出 −12.4s / −14.6s 仍被判 PASS。已改为只看本轮 `t0` 之后的投递，并对负延迟判失败。
2. `OrderkitTelemetryStale` 原用 `absent(ggo_http_requests_total)`：请求计数器按首次请求惰性建序列，重启后无流量时会一直 absent，告警卡在 firing 不解析。改用启动即存在的 `ggo_build_info`，并把「遥测告警必须解析」写进判据。修前那次跑，恢复后确实没有 resolved 记录。

### 仍未完成（UNKNOWN）

- **值班人确认 ≤10 分钟**：需要真人接警并记录处置，脚本不能代替。
- **强制采样 10 笔、10/10 可关联授权/写入/消费端**：X-04 试点已证 `traceparent→X-Trace-Id` 与写入记录（`order_events.trace_id`）10/10；但 orderkit 的 job 消费端拿到的是 worker 自己的 ctx（`kit/jobs` 不传递入队请求的 trace），消费端与请求的关联只能靠 payload。框架若要把异步段纳入同一条 trace，需要让 `Job` 携带 trace 上下文或消费端显式建 span，属 API 变更，本轮不做。
- **租户隔离告警**：orderkit 是单租户，无此信号。
- **5xx 与 p99 两条规则的端到端送达**：规则语义已由 `promtool test rules` 单测覆盖（触发 + 不误报各验证），但没有真实请求把这两条告警推到 webhook 的记录——那需要在生产装配上开故障注入或真实异常流量，当前不做。
- **构件获取过程留痕**：docker.io 前台 900s + 后台 10min 未落地；quay ≈30KB/s；GitHub release ≈20KB/s；最终由 `docker.m.daocloud.io` 在约 30 分钟拉完。这条只解释耗时，不构成结论。

## GitHub 发布面

`gh release view v0.1.0 --json assets` → `{"assets":[], "isDraft":false, "isPrerelease":false}`

- 发布存在、非草稿、非预发布。
- **无任何二进制/镜像资产**：因此「制品 SHA 与发布物对应」只能对本地构建成立，发布物本身不可核验。
- GitHub Actions：`push main` 触发过 ci 与 bench，均因账户计费锁未启动（`evidence/xpub-gh-publish.txt`）。

## 结论

本地可验收项基本达标；**生产准入所依赖的六类外部证据（安装、回滚、灾备、告警、灰度、长稳）仍未齐**：其中告警送达已在本地产出三轮数据（PASS），但仍缺值班人确认、逐笔关联与真实网关下的验证；其余五类一律记 UNKNOWN，不得用本地通过替代。

## B2/B4 演练脚手架（2026-12-14，本地探索性）

### 新增可执行件

| 文件 | 用途 | 关键约束 |
|---|---|---|
| `scripts/loadgen/`（Go，纯标准库 + 自检） | B2 固定速率发压端 | 输出 planned/sent/dropped/completed/ok/failed/timeouts/rps/p50/p95/p99；漏发即 exit 1，绝不把未送达算成成功 |
| `scripts/drill_backup_restore.sh` | B4 数据恢复 | `pg_dump -Fc` → 独立库 → 标记行 + 逐表计数；目标库必须以 `drill_` 开头，拒绝等于源库 |
| `scripts/drill_rollback.sh` | B4 版本回退 | 新→旧二进制切换，共用同一 SQLite 文件；探针 = `/readyz` 200 **且** `/captchaImage` 200 |

### 本地实测（单机 macOS，非生产，非试点）

**B4 备份恢复 ×3 轮**（`evidence/r3-drill-b4-3rounds.txt`）

| 轮 | dump ms | restore+verify ms | RTO ms | 表数 | count_mismatch | 标记行 |
|---|---:|---:|---:|---:|---:|---|
| 1 | 157 | 296 | 453 | 6 | 0 | 存在 |
| 2 | 220 | 295 | 515 | 6 | 0 | 存在 |
| 3 | 200 | 319 | 519 | 6 | 0 | 存在 |

**B4 版本回退 ×3 轮**（HEAD → `a499a89`，共用同一 SQLite 文件）

| 轮 | rollback_ms | 旧版 `/captchaImage` |
|---|---:|---|
| 1 | 986 | 200 |
| 2 | 511 | 200 |
| 3 | 520 | 200 |

**B2 探索性负载**（`evidence/r3-drill-b2-soak.txt`）

| 阶段 | 计划 | 实发 | 漏发 | ok | failed | timeouts | p95 | p99 | max |
|---|---:|---:|---:|---:|---:|---:|---:|---:|---:|
| 200 rps ×300s | 60,000 | 60,000 | 0 | 60,000 | 0 | 0 | 0.745 ms | 1.662 ms | 72.6 ms |
| 400 rps ×180s | 72,000 | 72,000 | 0 | 72,000 | 0 | 0 | 0.858 ms | 4.919 ms | 50.8 ms |

服务端 8 分钟内 `error_lines=0`（共 132,010 行访问日志）；进程 RSS 22,096 KB → 25,744 KB（+16.5%，8 分钟窗口，不足以判泄漏也不足以排除）。

### 72 小时长稳：未执行（记 UNKNOWN）

原因三条，缺一不可：

1. **没有试点环境**：本机只有单机 podman 与示例进程，无独立预生产拓扑、无业务流量。
2. **没有业务容量 P**：方案要求 P 取最近 30 天峰值或经业务确认的预测值；未定义就无法给出 1.5P/2P。
3. **运行窗口**：72 小时超出本会话可维持的时长，且宿主机会休眠；用断点续跑拼出来的数据不是连续长稳。

要真正执行，需要：真实目标地址 + 业务确认的 P + 不会被休眠打断且可观测的机器，并按 `01-environment-and-baseline.md` 记录工具链与制品摘要。

证据：`evidence/r3-drill-b2-load.txt`、`r3-drill-b4-backup.txt`、`r3-drill-b4-rollback.txt`、`r3-drills-gates.txt`。

### 这些数字为什么不能签 B2/B4

- 单机、单进程、无业务读写混合、无热点租户、无 1.5P/2P、无 72 小时。
- RTO 跑在 6 张表的玩具库上，不是生产数据规模。
- 回退是进程级切换，不含负载均衡、连接排空与跨版本共存窗口。
- 按 `docs/production-acceptance.md` §三，以上一律记 UNKNOWN；脚手架的作用是让真实环境**能产出**证据。

### 真实环境用法

```bash
# B2：P 由业务确认后填入
go run ./scripts/loadgen -url https://<target>/<path> -rate <P> -duration 60m -concurrency 64 \
  -header 'Authorization: Bearer <synthetic-token>'

# B4 数据恢复
CT=<pg-container> SRC_DB=<biz-db> bash scripts/drill_backup_restore.sh

# B4 回退
BASE_REV=<previous-tag> PORT=<port> bash scripts/drill_rollback.sh
```

### 过程中发现的一个操作陷阱

首次手工起服务时用 `( cd dir && nohup bin & echo $! > pid )`，pid 文件记下的是子 shell（46327），真实监听进程是 46329，导致 `kill $(cat pid)` 无效、端口残留。演练脚本改为直接 `bin ... &` + `wait $!` 后正常。凡是用 pidfile 管理长驻进程的地方都要按真实监听 PID 处理。

