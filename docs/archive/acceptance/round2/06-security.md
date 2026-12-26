# 06 · 安全与合规（R2 阶段 5）

## D-SEC-01 回归复扫（复测触发：工具链 ≥1.27.5）

R1 缺陷：go1.27.3 工具链 stdlib 七项已知漏洞（GO-2026-7052/7051/7049/7039/7038/7037/6859），已按 P7 前置整改关闭。R2 复扫（独立复现，非引用 R1 证据）：

- 通道：`GOTOOLCHAIN=go1.27.5` 官方工具链切换（gvm 路径直切会触发 compile/go tool 版本错配——GOROOT 混用，首次尝试失败已留痕于过程；GOTOOLCHAIN 通道自洽）。
- 三制品以 go1.27.5 重新构建：ggo / orderkit / ruoyi（`go version -m` 确认 go1.27.5，模块版本 v0.1.1-0.20261214064926-a499a89c447c；`+dirty` 后缀系未跟踪验收产物所致，跟踪树干净，与 R1 同条件）。
- govulncheck：**源码扫描 rc=0** + **三制品二进制扫描各 rc=0**，全部 No vulnerabilities found（evidence/r2-stage5-dsec01-govulncheck-go1275.txt）。
- **D-SEC-01 维持已关闭状态。**

## D-SEC-02 行为冒烟（复测触发：密钥准入相关改动）

R1 缺陷：演示服务密钥回退逻辑过宽，已按 P7-01（fail-closed resolveJWTSecret + --demo 显式开关）关闭。R2 三态冒烟（候选树，:8091，evidence/r2-stage5-dsec02-smoke.txt）：

| 状态 | 期望 | 实际 | 判定 |
|---|---|---|---|
| 无任何密钥启动 | 拒绝启动 rc=1 | rc=1，ERROR jwt secret is required…（指明 --jwt-secret/RUOYI_JWT_SECRET/--demo） | PASS |
| RUOYI_JWT_SECRET=short（5 字节） | 拒绝启动 rc=1 | rc=1，ERROR jwt secret too short: got 5 bytes, need >= 16 | PASS |
| `--demo` 启动 | 就绪探针 200 | listening addr=:8091，readyz=200 | PASS |

- **D-SEC-02 维持已关闭状态。** 行为与 P7-01 收口验收完全一致。

## 代码级安全面（抽查维持）

- 显式鉴权策略：audit GGO004 total=0（所有端点显式 Public/RequireAuth/RequirePerm）。
- 无新增加密/随机数/路径处理改动；X-PUB 未执行，无新发布面。
