# 11 · 复验方案（R3 之后）

## 触发条件 → 复验动作

| 触发 | 必跑 | 通过条件 |
|---|---|---|
| 修 D-R3-01（toolchain） | ~~已完成 2026-12-14 21:26~~；后续每次改动仍跑 `bash scripts/check_vuln.sh` + 五门禁 | rc=0 且 audit total=0 |
| 修 D-R3-02（模块路径/组织迁移） | 已完成 2026-12-14：`bash scripts/verify_release.sh v0.2.0` + 空目录 `go get` | `RESULT: PASS (missing=0)` |
| CI 解锁（可选补充，不阻塞 B） | `gh run list` + 同提交 `bash scripts/ci_local.sh` | 远端 success 且与本地同脚本一致；本地 CI 已足够，用户 2026-12-14 裁决不等待远端 |
| 本地 CI（当前权威） | `bash scripts/ci_local.sh` | `LOCAL-CI PASS`，退出码 0 |
| 改 `core/` 热路径 | 六样本基准 + `scripts/check_perf.py` 对照 P6-11 基线 + 覆盖率 | 比值 <1.10、分配不增、覆盖 ≥85% |
| 改鉴权/所有权 | `TestAuthorizationMatrix` ×3 + 变异探测 | 20/20 且变异恰 3 格失败 |
| 改事务/连接池 | `kit/data` 六类 ×3 + `TestTxPanicRollback` | 18/18 |
| 改分布式相关（core/kit 契约） | X-04 五组 ×3 重跑（本机 podman 三容器） | 27/21/21/12/24，fail=0 |
| 升 MQ/缓存/DB 版本 | X-05 对应组件 ×3 | 15/15 且版本留痕 |
| 要解锁 B | 补 P 容量定义 → B2 负载（P/1.5P/2P/72h）；B4 回滚+灾备三轮；B5 告警值班三轮 | 按 `production-acceptance.md` §三逐条 |
| B2/B4 脚手架 | `scripts/loadgen`、`scripts/drill_backup_restore.sh`、`scripts/drill_rollback.sh` 本地已跑通；B4 各 3 轮、B2 8 分钟探索段在档（见 09） | 真实环境填 P 与连接串后产出 72h/1.5P/2P 原始数据 |
| 要解锁 C | 灰度 1%/10%/50%/100% 四档记录 | 每档样本量与对账达标 |

## 复现环境（本机）

```bash
# 容器（应处于 running）
podman ps --format '{{.Names}} {{.Image}}'   # x04-redis / x04-nats / x04-pg
# 试点
cd /Users/rs/Desktop/project/ggo-pilot-x04
cd /Users/rs/Desktop/project/ggo-compat/mw-broker && go test -json -race -count=3 .
```

两处 `go.mod` 均以 `replace` 指向 `/Users/rs/Desktop/project/gGo-framework`，因此重跑即测当前工作树。

## 不建议重复的尝试

- 用 SQLite 结果外推 PostgreSQL 事务语义。
- 在单机 podman 上论证跨节点分区恢复。
- 在无发压端的情况下用 `go test -bench` 论证生产容量。

## 复验前置

1. AU-1（阈值）与 AU-2（B 结论更正）均已裁决：AU-1 采 H028；AU-2 接受更正，B 维持 UNKNOWN。
2. 复验窗口内保持工作树干净（除 `docs/acceptance/round3/` 未跟踪目录）。
