# 09 · 生产运维与灾难恢复验收（阶段 8）

- 对照 docs/production-acceptance.md（A 开发完成 A1–A5 / B 隔离预生产 B1–B5 / C 灰度止损 / D 稳定生产）。
- 本验收在本地候选树（HEAD 6c0bd96 + 工作树）执行；**无任何真实生产观察数据**。

## 9.1 可本地验证项

| 项 | 证据 | 结果 |
|---|---|---|
| 构建制品来源与完整性 | 全部源码可 `go build ./...`；制品 SHA 待干净窗口（05）；go mod verify all verified（01 节） | PASS（构建）/ 制品哈希待补 |
| 干净环境安装 | `bash scripts/verify_release.sh v0.0.0-acceptance-probe`（不落真实标签）→ rc=1 missing=7；`git tag` 计数 **0**、无远端 | **UNKNOWN**（0 标签 → 外部可安装性无法验证；开发方口径=H017 保持未达） |
| 启动/就绪/存活探针 | /healthz /readyz（core/health.go）+ ruoyi /readyz 实测先例；examples 启动测试随全量套件 | PASS（本地口径） |
| 优雅停机 | kit/jobs OnStop 排空回归（P6-09 修复后随全量套件）；http server shutdown 测试 | PASS（本地口径） |
| 新旧版本协同/滚动升级/迁移/备份恢复/告警/单点恢复/降级/回退 | **UNKNOWN**（无生产/预生产环境；P6-04 材料属接入前准备） | UNKNOWN |

## 9.2 生产准入建议目标对照（docs/production-acceptance.md 建议）

| 目标 | 状态 |
|---|---|
| 版本回退 ≤10 分钟 / RTO ≤30 分钟 / RPO=0 / 告警 ≤5 分钟 / 追踪关联 10/10 / 连续稳定 30 天 | 全部 **UNKNOWN**（无真实环境；严禁以本地结果宣称达标） |

## 9.3 判定

生产运维与灾难恢复维度：**UNKNOWN（环境缺失）**。B1–B5、C、D 全部不可判定；A 组见 12 终裁。本阶段结论：gGo 具备**进入隔离预生产的代码级前提**（构建/探针/优雅停机本地可证），但**不具备任何已验证的生产稳定性证据**。