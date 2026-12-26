# 06 · 安全与供应链（R3 阶段 5）

## 依赖与标准库

| 检查 | 命令 | 结果 |
|---|---|---|
| 模块校验 | `go mod verify` | all modules verified |
| 源码扫描（修复工具链） | `GOTOOLCHAIN=go1.27.5 govulncheck ./...` | **rc=0，No vulnerabilities found** |
| 制品扫描（默认工具链构建） | `govulncheck -mode=binary /tmp/ggo-r3`（go1.27.3 构建） | **rc=3，1 个可达 stdlib 漏洞** |
| 制品扫描（1.27.5 重建） | `govulncheck -mode=binary /tmp/ggo-r3-1275` | **rc=0，No vulnerabilities found** |

### D-R3-01（P1）默认工具链制品含可达 stdlib 漏洞

- 告警：**GO-2026-7038** — `encoding/json` 解码时未使用错误导致内存过度消耗。
- 版本：`encoding/json/v2@go1.27.3`，修复版本 `go1.27.5`。
- 可达符号（govulncheck 输出）：`json.Decoder.Decode`（×2）、`json.Marshal`（×4）、`json.MarshalEncode`。
- 交付路径：`core/binder.go` 的 JSON 绑定直接使用 `json.Decoder.Decode` 处理请求体 → 属不可信输入路径。
- 根因：`go.mod` 仅声明 `go 1.26.0`，**无 `toolchain` 指令**；本机默认 go1.27.3，任何 `go build` 都会产出含该漏洞的二进制。
- 已实证修复：同一源码用 go1.27.5 重建后扫描 0 漏洞（`evidence/r3-stage5-artifact-scan.txt`）。
- 影响面：发布页 `v0.1.0` **无二进制资产**（`gh release view --json assets` → `[]`），因此当前无「已发布的受影响制品」；风险在于下一次按默认工具链构建/打包即中招。

**修复状态（2026-12-14 21:26，已复验）**：`go.mod` 增 `toolchain go1.27.5`，新增 `scripts/check_vuln.sh` 并接入 CI 与 AGENTS 门禁。默认 `go build` 现产出 go1.27.5 制品，`govulncheck -mode=binary` → rc=0。证据 `evidence/r3-fix-dr301.txt`。

同时报告：扫描器另列出 6 个「模块内但未被调用」的漏洞，属不可达，不需处置，但要保留记录。

## 认证、授权、隔离

| 项 | 结果 | 证据 |
|---|---|---|
| 匿名/缺权/非所有者拒绝 | PASS，20 格 ×3 | `TestAuthorizationMatrix` |
| 所有权绕过检出 | PASS（变异恰 3 格失败） | 04 节 |
| 跨租户缓存串扰 | PASS，50 轮 | `TestCacheContract`（本轮重跑） |
| 重复投递导致重复效果 | PASS，100 次仅 1 次效果 | `TestBrokerContract` |
| 演示身份不带入生产装配 | **PASS（清单+本地）**：`deploy/orderkit/orderkit.yaml` 只配 JWT，无演示头开关；`TestExposureDemoHeaderRejected` 证只带 `X-Demo-User`/`X-Demo-Perms` 的写请求 401。集群内实际生效 **UNKNOWN**（无环境） | `deploy/orderkit/`、`examples/orderkit/exposure_test.go` |
| ruoyi 密钥缺省 fail-closed | PASS | `TestRuoYiJWTSecretPolicy`（D-SEC-02 修复后） |

## 日志与脱敏

- X-04 运维组断言：测试密钥在 AccessLog 中出现 **0 次**（AccessLog 仅记 request_id/method/path/status/bytes/duration_ms，结构性保证）。
- 仓库内未发现把密钥写入日志的路径（GGO002 total=0，错误只在边界记录一次）。
- 生产环境实盘脱敏：**UNKNOWN**（无环境）。

## 暴露面与供应链

| 项 | 结论 |
|---|---|
| 业务入口与诊断面分离（docs、metrics、pprof、健康） | **PASS（本地）**：业务入口四路全 404；管理面 pprof 默认 404、未配 Registry 时 metrics 404，显式开 Registry/pprof 后 200（`TestExposure`、`TestExposureAdminSide`、`TestExposureAdminMetricsAndPprof`） |
| 公网与管理网分别测试（真实网关/双端口） | **UNKNOWN**：无部署环境，本地只证明进程内白名单与回环管理端 |
| OWASP ASVS 条款选定与逐条记录 | **部分**：`docs/security/asvs-applicable.md` 已按 ASVS 5.0.0 L2 列出适用条款与逐条结论；框架侧 PASS，部署侧（TLS、网关、密钥库）仍 UNKNOWN |
| 密钥轮换 | **N/A（本轮）**：X-04 试点为明文回环无 TLS，已在 x04-verdict 留痕 |
| 发布资产完整性 | v0.1.0 **FAIL**（`missing=1`，旧模块路径 `github.com/ggo-framework/ggo` 不可下载，保留历史记录）；v0.2.0 **PASS**：`verify_release.sh v0.2.0` → `missing=0 mismatch=0`，空目录 `go get github.com/RunningShrimp/ggo@v0.2.0` 编译通过 |

## 结论

源码安全：PASS（修复工具链下 0 漏洞）。制品安全：D-R3-01 已修（`toolchain go1.27.5` + `scripts/check_vuln.sh` 入门禁，默认构建 0 漏洞）；v0.2.0 发布资产校验 PASS。

运行期安全：可本地验证的部分 PASS——演示头不进入生产装配、业务入口不暴露诊断面、pprof 默认关、ASVS L2 条款表已建立。仍为 UNKNOWN 的是**需要真实部署环境**的项：公网与管理网实网分离、网关到服务的身份可信边界、TLS 与证书、密钥托管与轮换、生产日志/追踪脱敏、真实集群内的清单生效。这些不得用本地测试推断通过。
