# 06 · 安全验收（阶段 5）

- 范围：授权内防御性检查（本仓副本），不对真实目标测试。
- 证据：`evidence/stage5-govulncheck.txt`（govulncheck 完整输出，2026-12-14 00:39）。

## 5.1 供应链 / 已知漏洞

命令：`go mod verify` → **all modules verified**（01 节）；`govulncheck ./...`（扫描器 v1.1.x，退出码 3）。

**结果：7 个 Go 标准库漏洞被代码路径触及；第三方模块 0 漏洞。**

| # | ID | 模块 | 修复版 | 仓库可达入口（示例） |
|---|---|---|---|---|
| 1 | GO-2026-7052 | net/http/internal/http2 | 1.27.5 | ReverseProxy 转发 trailers（kit/obs/admin.go 反代路径） |
| 2 | GO-2026-7051 | net/http | 1.27.5 | IDNA 处理 CPU 消耗 |
| 3 | GO-2026-7049 | net/http | 1.27.5 | HTTPS 代理连接池 |
| 4 | GO-2026-7039 | mime/multipart | 1.27.5 | multipart 表头内存（binder 上传路径） |
| 5 | GO-2026-7038 | encoding/json | 1.27.5 | JSON 解码错误内存（binder/schema） |
| 6 | GO-2026-7037 | net/http(+httputil) | 1.27.5 | media type 解析分配 |
| 7 | GO-2026-6859 | net/http | 1.27.4 | **HTTP/1 server crash：MaxBytesReader header race**（core/middleware.go MaxBodyMiddleware 正在使用 MaxBytesReader） |

判定：**FAIL（工具链层面，非代码缺陷）**。当前 go1.27.3；全部 7 项在 go1.27.4/1.27.5 修复。处置依据沿用 docs/acceptance-baseline.md「扫描处置依据」：不能断言线上存在七个可利用漏洞，也不能凭版本号关闭告警——作为**生产准入前置条件**登记：升级工具链 ≥1.27.5 后整树复扫归零 + 对交付二进制 `govulncheck -mode=binary` 复验（制品扫描待干净窗口构建后补录）。缺陷登记：D-SEC-01（P2，见 10）。

复验收口（2026-12-14，用户裁决「立即升级」）：工具链 go1.27.5 落地后整树复扫归零——源码 `govulncheck ./...` rc=0「No vulnerabilities found」；交付二进制 ggo-cli/orderkit/ruoyi `-mode=binary` 全部 rc=0（go version -m=go1.27.5）。升级后五门禁全绿。证据：evidence/remediation-dsec01-gates-go1275.txt、evidence/remediation-dsec01-govulncheck-go1275.txt。D-SEC-01 关闭（10 报告同步）；D-SEC-02 为唯一剩余安全项。

## 5.2 认证 / 权限 / 租户隔离（新鲜复验）

| 检查 | 命令/位置 | 结果 |
|---|---|---|
| 端点必须显式鉴权（unset 拒绝启动） | `go test -race ./core -run ^TestStrictAuthRejectsUnsetEndpoints$` | ok（00:39） |
| 身份/权限矩阵 20 格（含非本人 403） | examples/order authorization_matrix_test.go（阶段 3 三轮复验） | 待三轮窗口 |
| 管理端/pprof/docs 暴露面 | `go test -race ./examples/orderkit -run ^TestExposure$` | ok（00:39） |
| JWT/JWKS/APIKey 凭据校验与失效 | kit/auth 全包测试（TestJWTVerifierHS256/Rejects/RS256/ES256、JWKS fail-fast、APIKey ≥16B/digest） | 随全量 -race 套件（在途） |
| 租户隔离 | examples/ruoyi 租户维度 + order owner 语义 | 随全量套件/阶段 3 |

## 5.3 脱敏

| 检查 | 命令 | 结果 |
|---|---|---|
| 日志敏感键脱敏 | `go test -race ./kit/obs -run TestLoggerRedactsSensitiveKeys` | ok（00:39） |
| 配置脱敏（secret 标签 → ***REDACTED***） | `go test -race ./kit/config -run Redact` | ok（00:39） |

## 5.4 资源限制与默认安全

- 请求体上限 MaxBody 中间件默认启用链（core/middleware.go；MaxBytesReader 与 GO-2026-6859 关联已登记 5.1）。
- 限流/熔断/超时（kit/resilience）与队列上限（kit/jobs ErrQueueFull 非阻塞）随阶段 3/全量套件复验。
- 演示身份逐装配点复核（已完成，00:41）：① examples/orderkit → kit/auth JWT（orderkit-jwt），无演示身份；② examples/order → 教学 demoVerifier（X-Demo-* 头），contract_parity_test 断言凭证真实性（401 无头/200 带头），属预期教学形态；③ examples/ruoyi → **D-SEC-02（P2）→ 已修复关闭（2026-12-14 P7-01）**：原缺陷为 jwt-secret 缺省静默回退硬编码演示密钥；现 `resolveJWTSecret`（examples/ruoyi/secret.go）fail-closed——缺密钥/长度 <16 拒绝启动，演示密钥须显式 `--demo`；回归 `TestRuoYiJWTSecretPolicy` 全过 + 行为冒烟三态验证（无密钥 rc=1 / 短密钥 rc=1 / `--demo` readyz ok）。testkit 身份仅测试装配。

## 5.5 业务审计记录

- examples/ruoyi 操作日志（operlog.go 经 kit/jobs 异步落库）随全量套件验证；**完整性对抗**（丢任务/panic 时审计是否缺页）属阶段 3 扩展项，本地桩环境内有限验证 → 真实代理语义 UNKNOWN（同 P5-14/B12 边界）。

## 5.6 凭据生命周期清单（新鲜复验）

| 凭据 | 过期/失效路径 | 证据 |
|---|---|---|
| JWT | exp/nbf 校验（TestJWTVerifierRejects 系列，含过期与签名错误） | kit/auth 全包 ok（随全量 -race 套件） |
| JWKS | 轮换：RefreshInterval 后台刷新 + singleflight；构造期 fail-fast（TestJWKSVerifier*） | 同上 |
| APIKey | 明文>=16B / 64-hex digest 构造校验；前缀不匹配即 401 | TestAPIKeyVerifier*（含 3 个负例构造） |
| ruoyi JWT secret | flag/env 注入；缺省 fail-closed 拒启，演示密钥须显式 --demo（D-SEC-02 已关闭 2026-12-14） | 5.4 节 |

## 遗留待办（本阶段收尾状态）

1. 交付二进制 govulncheck -mode=binary → 已完成（00:44）：/tmp/acc-bin-orderkit 扫描 rc=3，与源码扫描同批 7 项 stdlib 告警（其中 2 项 imported-not-called）；evidence/stage5-govulncheck-binary.txt。结论不变：D-SEC-01，升级 >=1.27.5 后复验归零。→ 已复验归零并关闭（2026-12-14，见 5.1 复验收口段）。
2. 演示身份逐装配点复核 → 已完成（见 5.4，D-SEC-02 登记并已关闭 P7-01）。
3. 凭据生命周期清单化 → 已完成（见 5.6）。

1. 交付二进制 govulncheck -mode=binary（候干净窗口）。
2. 演示身份逐装配点 grep 复核（orderkit/order/ruoyi 三处）。
3. 凭据生命周期（JWT 过期/JWKS 轮换/APIKey 失效路径）专项用例复跑清单化。
