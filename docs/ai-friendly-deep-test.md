# gGo 框架 AI 友好性深测报告 · examples/ruoyi 若依后台

> 日期：2026-12-10 · 基线：HEAD 1d2b4b4（起测）· 执行：独立干净上下文 agent（只凭仓库文档与代码，零外部知识注入）
> 方法：通读 AGENTS.md / docs/roadmap.md / examples/ruoyi/*.go / schema.sql → 构建 SQLite 后端 → Python E2E/渗透矩阵（98 用例）→ 缺陷定位与最小修复 → 回归。

## 一、测试环境与执行

| 项 | 值 |
|---|---|
| 后端 | `cd examples/ruoyi && go build -o /tmp/ruoyi-server . && nohup /tmp/ruoyi-server -db /tmp/ruoyi-deeptest.db &`，端口 8080，`/readyz` 探活 |
| 数据库 | SQLite（modernc 驱动，WAL + busy_timeout，`db.go openDB`），每轮全新 `/tmp/ruoyi-deeptest.db` |
| 测试脚本 | `/tmp/ruoyi-e2e.py`（Python stdlib，ThreadPoolExecutor 并发段），不入库 |
| 回归门禁 | `go test -race ./examples/ruoyi/...` 与全仓 `go test -race ./...`（12 包全绿）、`go vet` 干净 |
| GOCACHE 陷阱 | 默认缓存目录沙箱不可写，须 `export GOCACHE=$PWD/.gocache GOMODCACHE=$PWD/.gomodcache`（AGENTS.md 已载） |

## 二、测试矩阵与结果（PASS=97 / FAIL=1 / TOTAL=98）

| # | 分组 | 用例数 | 结果 | 关键验证点 |
|---|---|---|---|---|
| 1 | 正常链路 | 28 | 27P/1" | captchaImage→login→token→getInfo/getRouters；user/role/menu/dept/post/dict/param/config/log/notice 全列表；全子系统 CRUD+清理闭环 |
| 2 | 鉴权与越权 | 9 | 9P | 无/伪造/篡改签名/alg=none/垃圾 token 全 401；ry 普通角色写操作 403、有权限只读路由 200 |
| 3 | 恶意与边界输入 | 42 | 42P | 24 组 SQLi（6 端点×4 payload：`' OR '1'='1`、堆叠 `DROP TABLE`、`UNION SELECT`、`a%' OR 1=1--`）全部安全且表存活；空 body/非法 JSON/错型/null/无 Content-Type 均 <500 无栈泄漏；超长字段、pageNum=0、pageSize=-1/99999/非数字、path id=abc/超大/负数、404/405、路径遍历、XSS 存储（前端转义责任，观察项） |
| 4 | 登录边界 | 4 | 4P | 错密码/不存在用户拒绝、username 长度校验、失败写 sys_logininfor 审计 |
| 5 | 并发压力 | 4 | 4P | 50 并发登录 0 失败；30 并发写 0 失败、total 精确+30；`-race` 下 12 包全绿无数据竞争 |
| 6 | 响应契约 | 7 | 7P | 分页列表恒 `{code,msg,rows,total}`；空结果 `rows:[]` 非 null；getInfo 形状完整 |
| 7 | 健康检查 | 4 | 4P | readyz/healthz 200，含 sqlite 健康子检查 |

"唯一 FAIL：captchaImage 期望 uuid 非空，实际 `captchaEnabled:false,uuid:""` —— **演示配置有意关闭验证码**，非缺陷（AGENTS.md 响应契约节已载）。若依原版语义（menu/dept 全量 `data[]` 不分页）已按原版契约对齐验证。

## 三、问题清单与修复

### 已修复（本次，均带回归测试）

| ID | 严重度 | 层 | 问题 | 根因 | 修复 |
|---|---|---|---|---|---|
| R1 | 中 | 示例种子 | ry/common 角色登录后所有 RequirePerm 路由 403（零授权） | `sys_role_menu` 种子只配 role 1，与若依原版 role 2 有查询授权不符 | 18739c3：补 role 2 只读授权组（INSERT OR IGNORE，存量库重启生效）；TestCommonRoleReadOnly |
| R2 | 中 | 示例实现 | 软删账号重名新增返回裸 500 INTERNAL_ERROR（应 409） | `addUser/addRole` 唯一键预检查带 `del_flag='0'` 过滤，而 UNIQUE 约束覆盖全部行：软删行漏过预检查、INSERT 撞约束 | dc8726d：去掉两处 del_flag 过滤，与 dict/type 预检查口径一致；TestDuplicateUserNameConflict（b264df5） |

### 定性为有意设计、不修（留档）

| ID | 现象 | 定性依据 |
|---|---|---|
| D1 | pageNum=0 返回 200 首页（而非 422） | core/validator.go `makeValidators` 数值 min/max 刻意跳过零值（可选数值字段语义）；负 OFFSET 由 SQLite 安全消化，无 5xx/无注入面。改语义属 core API 语义变更，超出本次授权 |
| D2 | 404/错误响应为框架统一信封 `{"error":{"code":"NOT_FOUND",...}}` 而非若依 `{code:500}` | AGENTS.md 载明有意偏离：真实 HTTP 状态码承载错误类（401/403/404/409/422），前端按状态码分支 |
| D3 | captchaEnabled:false | 演示配置 |
| D4 | XSS payload 存储原文返回 | 存储型 XSS 由前端转义（若依原版同构）；后端不过滤是原版行为，观察项非缺陷 |

### 结论：本次深测未发现框架（core/）缺陷

上一轮实证线（a5a5eb9）已由同类压测修复过 core/binder 匿名嵌入缺陷；本轮 98 用例矩阵（含 24 组 SQLi、5 类畸形 payload、50 并发登录、30 并发写、-race）未再压出框架层缺陷。显式 auth policy、单次错误处理（日志含 request_id + cause_chain，响应无栈泄漏）、参数化 SQL、函数式选项约束在全部对抗用例下成立。

## 四、企业级能力结论

- **安全**：SQL 注入全防（全参数化 + 编译期绑定计划）；JWT 鉴权链（HS256 手工实现，alg=none/篡改/伪造全拒）；RBAC RequirePerm 粒度到按钮级权限串；登录/操作双审计队列异步落库。
- **健壮性**：畸形输入 42 用例零 5xx 零栈泄漏（错误统一映射 401/403/404/409/422/400）；并发 80 路零失败、计数精确；-race 干净。
- **契约一致性**：成功 `{code,msg,rows/total/data}`、错误按 HTTP 状态码分类，前端可单一规则消费。
- **缺口（非阻塞，已在 roadmap）**：tool/gen、monitor/druid、server 指标无后端实现；验证码演示关闭；数据权限（data_scope）为默认全量。

## 五、AI 友好性评估（干净上下文 Agent 视角）

### 高分项（evidence-backed）

1. **AGENTS.md 信息密度**：<3K 字符入口 + docs/ 分层真源，agent 首轮即定位到模块注册、auth policy、响应契约；本 agent 零提问完成全链路理解。
2. **反直觉约束已显式化**：响应契约偏离（真实状态码 vs 若依恒 200）、nohup+pidfile 要求、GOCACHE 沙箱陷阱、8080 端口 IPv4/IPv6 占用陷阱均入 AGENTS.md——本次实战中端口陷阱再次生效（详见下），文档救场一次。
3. **结构可预测**：module() 注册 + RequirePerm 声明式鉴权 + R/DataR/TableR 三种响应形状，跨子系统模式一致，agent 读完 user 模块即可预测其余七个。
4. **testkit/TestApp**：内存外临时 SQLite 全链路装配一次到位（`newRuoYiApp` 30 行），回归测试增量成本低。

### 摩擦项（含实证）

1. **端口占用陷阱复发**：本次测试中 :8080 被一昨日遗留旧二进制（IPv4 localhost 监听）抢占，新 server 仅绑 IPv6 通配，请求全打旧进程 → 「登录 invalid JSON」假故障，浪费一轮排查。AGENTS.md 已写明 `lsof -iTCP:8080 -sTCP:LISTEN` 检查，但**框架可做得更好**：启动时检测既有监听并在日志中告警，或 `scripts/ruoyi-dev.sh` 作为唯一推荐入口（内置占用处理）。
2. **演示配置分散**：captchaEnabled 在 auth 服务里、initPassword 在 sys_config 表里，agent 需读两处代码+一处种子才能拼全登录行为面。
3. **build harness 侧**（非仓库问题）：AI 会话回收后台进程/沙箱限制缓存目录两项陷阱均已文档化，但依赖 agent 先读 AGENTS.md；harness 层持久化（pidfile + 会话外守护）仍是必要前提。

### 评分（1–5）

| 维度 | 分 | 依据 |
|---|---|---|
| 文档导航 | 5 | AGENTS.md 入口 + docs 分层，零提问理解 |
| 代码可预测性 | 5 | 八子系统模式统一，读一知七 |
| 约束显式化 | 5 | 反直觉语义全部文档化且经两轮实战验证 |
| 测试友好度 | 4 | testkit 高效；端口/进程生命周期陷阱仍需 agent 自觉 |
| 错误可诊断性 | 4 | request_id + cause_chain 结构化日志优秀；无 /debug 端点（非本期范围） |

**总评：4.6/5。** gGo 以零依赖 core 支撑完整若依八子系统，企业级安全/健壮性/契约三面在对抗矩阵下全部成立；对 AI 的核心价值是「约束前置 + 结构统一 + 文档救场」，两次独立 agent 干净上下文实证（本报告 + a5a5eb9 轮）均未提问完成交付。

## 六、提交清单与进程处置

| commit | 内容 |
|---|---|
| 18739c3 | fix(ruoyi): common 角色只读权限种子 |
| dc8726d | fix(ruoyi): 唯一键预检查覆盖软删行（409 非 500） |
| b264df5 | test(ruoyi): 两条回归测试 |
| （本文档提交） | docs: 本报告 |

- 后端进程：**保留运行**（pid 见 `/tmp/ruoyi-server.pid`，日志 `/tmp/ruoyi-server.log`，数据库 `/tmp/ruoyi-deeptest.db`），供 lead 复核与前端演示；复验后 `kill $(cat /tmp/ruoyi-server.pid)` 即可。
- 测试脚本 `/tmp/ruoyi-e2e.py`、原始输出 `/tmp/ruoyi-e2e-final.txt`：留在 /tmp，不入库。
