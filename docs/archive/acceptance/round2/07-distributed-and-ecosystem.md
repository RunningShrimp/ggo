# 07 · 分布式与生态（R2 阶段 6）

## 发布完整性（R2 新增触发：本地标签 v0.1.0 已存在）

- 标签：v0.1.0 → 60cf49b0c69baa36641d5326095a9061b2d93428（2026-12-14 09:10，X-01 本地预演授权）；`git merge-base --is-ancestor` 确认为候选 a499a89 之祖先（ANCESTOR-OK）。
- `bash scripts/verify_release.sh v0.1.0 --skip-install`：**RESULT: PASS（missing=0 mismatch=0）**——toolchain ≥1.26、tag 存在、LICENSE Apache-2.0、CONTRIBUTING 非空、CHANGELOG 首版本 0.1.0 匹配、第三方声明覆盖 x/crypto + x/tools + modernc.org/sqlite、CLI 版本 0.1.0 匹配（evidence/r2-stage7-verify-release.txt）。
- 与 R1 对照：R1 时 verify_release rc=1 missing=7；R2 缺项全部补齐。**R1 的发布资产缺口已消除（本地预演口径）。**
- 制品 SHA256（go1.27.5 构建，evidence/r2-stage7-artifact-sha.txt）：
  - ggo `50221a075db0d615584ffec42277b18ac2d074febf2a091b243ab0a13d2b7653`
  - orderkit `751d0e892a00039ccf3ab9d19a5371a8451a43344713bfe2c4b762b5449b4f87`
  - ruoyi `70151b3ab1192ccfa8df022e023abe777fe6c81db1588b574b3d884d377d3886`
- 边界声明：本地标签 + 本地验证；无公开远端（git remote 为空），**不构成已发布口径**（X-PUB 待授权）。

## CLI/MCP 真实运行探针（候选树复跑）

- `ggo version` → `ggo 0.1.0`（与标签一致）。
- `ggo mcp` stdin EOF 正常退出 rc=0（live 复证 server.go 的 EOF 退出路径）。
- MCP stdio 探针（进程组隔离 + 直接执行编译产物，避免 go run 包装进程孤儿缺陷）：initialize 握手 INIT-OK=True；tools/list 返回 5 工具 {ggo_project_map, ggo_endpoint_inspect, ggo_check_diff, ggo_run_behavior_test, ggo_contract_snapshot}，**集合与 R1 完全一致**（evidence/r2-stage7-cli-mcp-probe.txt；集合比较顺序无关）。
- `go test -race -count=1 ./cmd/ggo/mcp -run 'ContractSnapshot|ContractParity'` → ok（契约快照/对等新鲜通过）。

## 分布式与生态外部项（如实维持未测）

| 项 | 状态 | 与 R1 差异 |
|---|---|---|
| 分布式联调组合（X-04） | WAIT，无真实多副本环境 | 无 |
| 真实第三方组件（X-05） | WAIT | 无 |
| 采纳记录（X-06） | 0 条合格记录（校验器就绪） | 无 |
| module 下载量 / stars / 发布节奏 | N/A / 0（无公开远端；本地 1 个标签） | 标签 0→1（本地预演，不计公开节奏） |
