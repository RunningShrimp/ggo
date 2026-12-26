# 01 · 环境与验收基线（R2 · 阶段 0）

- 冻结时间：2026-12-14 16:45 +08:00（独立验收第二轮，以下简称 R2）
- R1 关系：R1（docs/acceptance/ 根目录 13 报告）候选=6c0bd96+工作树（43 修改+67 未跟踪，SHA 6f20c08b…770，终裁 A=PASS/B=PASS/C=FAIL/D=UNKNOWN）。R1 定稿后全部工作已提交，候选变更 → 按 01（R1）漂移规则，R2 独立建目录 docs/acceptance/round2/，证据不与 R1 拼接。
- 原始输出：evidence/r2-stage0-env.txt；逐文件清单：evidence/r2-stage0-manifest.txt

## 候选版本

| 项 | 值 |
|---|---|
| 分支 | superproject-init |
| HEAD | a499a89c447cbdd547a2975487c868aa420a17ee（干净树，`git status --short` 0 行） |
| 最近提交 | a499a89 docs 收口 → 694ab15 用量回填 → beb9bb0 批跑数据 → 35c3a20 P7-02 → 1883a05 P7-01 |
| 标签 | v0.1.0（本地，X-01 预演产物；无远端） |
| 远端 | 无 |
| 源码清单 | 849 文件（git ls-files 全集，排除 .env/.mimosa/.v2c/AGENTS.md.suggested.md），聚合 SHA-256 `f3f352600b3f8f6d474377300ece8af4b1a624680eda4122b9623491c9dbee02` |

## 工具链与宿主

- Go go1.27.3 darwin/arm64；GOTOOLCHAIN=auto；go.mod `go 1.26.0` **无 toolchain 钉版**（R1 期 D-SEC-01 整改用 GOTOOLCHAIN=go1.27.5 覆盖跑门禁，evidence/remediation-dsec01-gates-go1275.txt——R2 §安全将复核两种工具链口径）
- 宿主：Apple M4，10 逻辑核，24 GiB（25769803776B），macOS 27.2.1（26B131）——与 R1 同机同链
- `go mod verify`：all modules verified（exit 0）；`go list -m all` 30 条

## 开发队列状态（R2 冻结时点）

- 任务行 41：P5-01..17 全 DONE（17）、P6-01..05/07..11 DONE（10）、P6-06 WAIT、P7-01/P7-02 DONE、X-01/X-02/X-07 DONE、X-03..06/X-08..11 WAIT（8）。
- 直方图：**32 DONE / 9 WAIT / 0 TODO / 0 DOING / 0 BLOCKED**。授权范围内开发与评测任务全部 DONE（H001–H033）。

## R2 相对 R1 的变更面（决定复测范围）

1. P7-01 D-SEC-02 修复（examples/ruoyi secret.go/main.go/scripts）——R1 终稿（09:50 修订）已复判其关闭，但按规则须在 a499a89 重验（回归测试+行为冒烟）。
2. P7-02 + X-07 v2（evals/ 全量：任务集 v2、runner 计量、130 样本数据、PROTOCOL 冻结）——R1 的 08 只含 X-02 v1 数据+协议，X-07 v2 数据为新增验收输入（08 已于 14:48 回填 §5，R2 须独立复核 summarize 与样本审计）。
3. analyzer GGO003 扩展（P6-08）与 core/kit 热路径基准优化（P6-10）+迁移对照（P6-11）——R1 冻结在 00:36，这些改动后于 R1 基线但含于 R1 后期修订口径；R2 全量重验（五门禁+基准对照+覆盖率）。
4. 提交化：候选从「工作树」变为「干净 HEAD」——R1 的『候选=HEAD+工作树』口径不再适用，R2 以 git 对象为准，可复性更强。

## 每轮源码摘要复核口径（沿用 R1）

- 每轮开工重算 `shasum -a 256 docs/acceptance/round2/evidence/r2-stage0-manifest.txt` 与冻结值比对；漂移即分版本记证据。
- 基准与多轮 -race 无并发批跑干扰（X-07 批跑已收口），可立即执行干净窗口测量。