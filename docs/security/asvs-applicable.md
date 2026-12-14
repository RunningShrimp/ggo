# ASVS 适用条款与本地证据

- 版本：OWASP ASVS 5.0.0
- 目标级别：L2；下表只记录框架侧已有证据，未逐条验证
- 范围：gGo `core`/`kit` 与 `examples/orderkit`；部署、网关、TLS 与运维控制在部署方
- 结论口径：PASS=有本地自动化证据；UNKNOWN=需要部署环境或人工验证；N/A=本仓不适用

| 章节 | 适用条款（示例） | 本仓证据 | 结论 |
|---|---|---|---|
| V1 编码 | 输出编码、JSON 序列化 | `encoding/json` 统一编码；`core/binder_extra_test.go` | PASS（框架侧） |
| V2 校验 | 输入长度/范围/必填 | `validate:"required,min,max"`；`core/validator_required_test.go`、`core/binder_extra_test.go` | PASS |
| V3 会话 | JWT 算法白名单、iss/aud/exp | `kit/auth/auth_test.go`（伪造/失效/过期） | PASS（本地）；吊销与会话存储 UNKNOWN |
| V4 访问控制 | 每条路由显式策略、资源归属 | GGO004；`examples/order/authorization_matrix_test.go` 20/20 | PASS |
| V5 文件处理 | 上传/下载 | 范围内无文件上传端点 | N/A |
| V6 密码学 | 算法白名单、随机数 | HMAC/RS256/ES256；`crypto/rand`；`kit/auth` | PASS（本地）；密钥托管/轮换 UNKNOWN |
| V7 错误与日志 | 单一错误处理、不泄漏内部信息 | GGO002；`core/error_test.go`；pprof 默认关 | PASS；生产日志脱敏 UNKNOWN |
| V8 数据保护 | PII、日志中的敏感值 | 框架不定义业务 PII 字段 | UNKNOWN（业务侧） |
| V9 通信 | TLS、证书 | 由部署方终止 TLS，本仓不提供监听器配置 | UNKNOWN（部署侧） |
| V10 恶意代码 | 反序列化/动态执行 | 无插件、无 eval、无任意反序列化 | N/A |
| V11 业务逻辑 | 状态机、幂等、并发条件写 | `state_invariants_test.go`；B3 真实驱动六类事务 18/18 | PASS |
| V12 资源 | 请求体上限、连接池/队列上限 | `core` body limit；`kit/data` 连接池；`kit/jobs` 有界队列 | PASS |
| V13 API | 端点鉴权、错误码语义 | GGO004 audit total=0；`TestExposure` | PASS（本地） |
| V14 配置 | 环境覆盖、secret 脱敏 | `kit/config` 测试；secretfile 展开 | PASS（本地）；生产密钥库 UNKNOWN |

未验证项不得用本表替代部署方 ASVS 评估。新增证据时同步更新行内的测试名与结论。
