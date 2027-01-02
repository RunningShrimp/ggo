# gGo 架构宪法（Architecture Constitution）

本宪法是 gGo v0.5 / v1.0 重构与长期演进的最高约束，效力高于具体规格、设计文档与实现偏好。所有 `REQ-*` 规格与 `T*.*` 任务默认继承全部条款。

---

## 1. 九条不可违背工程铁律（P1–P9）

| 编号 | 铁律 | 可机械验证的验收口径 |
|---|---|---|
| **P1** | **`core/` 零第三方依赖** | 在仓库外新建独立临时 Go 模块执行 `go get github.com/RunningShrimp/ggo/core` 后，`go list -m all` 除自身与 `core` 模块外含 **0 个外部模块**。 |
| **P2** | **禁用 `func init()` 与可变包级依赖** | `GGO003` 扫描全仓库生产与测试包（不再局限于 `internal/modules/*`），拦截 `init()` 以及 `*sql.DB`、`*pgxpool.Pool`、`*gorm.DB`、`*sqlx.DB`、`*http.Client`、`*grpc.ClientConn`、redis client、可变包级 `map` 等依赖；豁免须写成 `// ggo:allow GGO003 <reason>`（全仓生产代码现共 18 处 `// ggo:allow`：`core/httpx/bind.go` ×13 `GGO009`、`kit/client/propagator.go` ×3 `GGO005`、`contrib/obs/prom/prom.go` ×2 `GGO007`；`GGO003` 仅测试桩 `kit/data/data_test.go:32` ×1）。 |
| **P3** | **统一带校验函数选项构造器** | 全部带校验的构造器（无论是否 `New*` 前缀）均使用返回 `error` 的选项（`type Option func(*cfg) error`），构造期防御 `nil` option；**禁止保留无人接收的僵尸导出 `*Config` 结构体**。 |
| **P4** | **显式鉴权与最小暴露面** | 全部业务端点（含 `Raw`）必须显式声明 `Public()`、`RequireAuth()` 或 `RequirePerm(...)`；鉴权通过后 `Principal` 必写入 `r.Context()` 供 `Raw` 与后置中间件读取；业务监听口**默认不挂载** `/docs`、`/docs/openapi.json` 及明细 `/readyz`。 |
| **P5** | **错误单一处理原则** | 下层以 `%w` 包装返回，边界单次记日志并映射响应，**禁止既记日志又返回，也禁止静默吞错**；`GGO002` 不再豁免 `core/` 且完整识别 `fmt.Errorf("%w")`、`errors.Join` 与命名返回值。 |
| **P6** | **安全优先于微优化** | **`core/` 严禁在 `core/httpx/bind.go` 之外导入或使用 `"unsafe"`**（`core/contract`、`core/spi`、`core/host`、全部 `*_test.go` 与 `core/httpx` 其余文件均为零 `"unsafe"`）；唯一受控例外为 `core/httpx/bind.go` 基于启动期尺寸校验与 `reflect.StructField.Offset` 的绑定/校验计划（由 `-race`、`FuzzBindAndValidate` 与 `ci_local.sh` 机械守卫，热路径禁止重复 Tag 解析与未缓存反射；OpenAPI 文档在启动期预构建只读缓存）。 |
| **P7** | **一切资源有界且可取消** | 每个 goroutine 必须有显式退出信号（`ctx`/close channel）、结构化等待归属（`WaitGroup`/`errgroup`）与 `recover()` 边界；所有队列、连接池、缓存、指标标签基数、HTTP 读写超时与健康探针并发必须配置上限并共享停机截止时间。 |
| **P8** | **默认安全（Fail-Closed）** | HS256 密钥 ≥32 字节、RSA ≥2048 位且 `e>=3` 为奇数、强制校验 `exp`、禁对称/非对称混用、JWKS 强制 HTTPS 与禁重定向；输入校验遇未知/畸形规则启动必失败；默认输出安全响应头；JSON 端点校验 `Content-Type`；CLI/MCP 外部命令必须严格正则白名单 + `--` 隔离，文件读取必须经 `os.Root` 限域。 |
| **P9** | **每一行代码都是负担** | **删除优先（Deletion-First）**：变更前先评估删除旧路径、复用标准库、组合已有能力或委托成熟外部 `contrib/*` 模块。**禁止假减法**：净成本 = 框架生产代码 + 必要测试 + 生成物 + 转嫁业务方的样板胶水。**禁止在 `kit/` 手写 RFC 协议/加密轮子**（YAML、JWT/JWKS/OIDC、Prometheus、OTel、MCP 传输层统一封装成熟 OSS SDK）。 |

---

## 2. Multi-Module `go.work` 依赖拓扑

彻底废除单一根目录 `go.mod`，采用 **9 模块** 工作区多模块严格单向隔离：

```mermaid
flowchart LR
    CORE["core/<br/>(go.mod: 0 外部依赖)"]
    KIT["kit/<br/>(go.mod: core + stdlib, 含 openapi)"]
    CONTRIB["contrib/<br/>(go.mod: 通用适配器)"]
    OBS["contrib/obs/<br/>(go.mod: otel + prom)"]
    NACOS["contrib/nacos/<br/>(go.mod: nacos config/registry)"]
    TESTKIT["testkit/<br/>(go.mod: core + stdlib)"]
    ANALYZER["analyzer/<br/>(go.mod: x/tools 隔离)"]
    CMD["cmd/ggo/<br/>(go.mod: analyzer + mcp go-sdk)"]
    EX["examples/<br/>(独立 go.mod: 含 interop/recipes/loadgen)"]

    KIT --> CORE
    CONTRIB --> CORE
    CONTRIB -.可选适配.-> KIT
    OBS --> CORE
    NACOS --> CORE
    TESTKIT --> CORE
    CMD --> ANALYZER
    EX --> CORE
    EX --> KIT
    EX -.按需引入.-> CONTRIB
    EX -.按需引入.-> OBS
    EX -.按需引入.-> NACOS
```

### 硬性依赖边界规则
1. `core/` 只允许导入 Go 标准库（最低版本 Go `1.26.0`），内部划分为 `core/host`、`core/contract`、`core/spi`、`core/httpx` 四个低耦合子包。
2. `kit/` 只允许导入 `core/` 与 Go 标准库（含下沉的 `kit/openapi`），且各 `kit` 子包之间**禁止横向依赖**。
3. `contrib/`、`contrib/obs/`、`contrib/nacos/` 为 3 个独立 `go.mod` 适配器模块，按重依赖域隔离成熟社区 SDK，绝不回流污染 `core/` 或 `kit/`。
4. `testkit/`、`analyzer/`、`cmd/ggo/` 属于开发/CI 期工具层（Harness），严禁进入任何生产运行时依赖图。
5. 业务模块 `internal/modules/<domain>/{domain,app}` 禁止导入 `contrib/*`、数据库驱动、网络 SDK 或其他模块的内部实现包（由 `GGO001` 机械强制）。

---

## 3. 逐包非测试 Go 代码量硬预算（SLOC Ceiling）

### 修订案 A-1 与补充修订案 A-2、A-3、A-4、A-5（项目负责人已批准，适用于 v1.0 至 v2.0）

本次裁决按[演进路线图第 5 节](../roadmap-v1-to-v2.md#5-宪法修订案-sloc-天花板已批准修订案-a-5-现行口径)同步调整五个模块的硬上限，P1–P9 和依赖边界保持不变。历史 A-1 至 A-4 采用物理行口径（含空行与注释）；自修订案 A-5 起改为非空、非注释 Go 代码行（SLOC），排除 `testdata/` 与 `evals/`。用 `python3 scripts/check_loc.py` 逐项检查。

S2-T1 实测加入事务 Outbox 后，`kit/` 达到 3,512 行。补充修订案 A-2 将其上限从 3,300 行调整到 4,100 行，五模块合计上限从 11,650 行调整到 12,450 行。其余四项上限、统计口径、依赖拓扑与 P1–P9 保持不变。

S3-T4 接入运行时 MCP 诊断后，`cmd/ggo/` 实测 2,789 行。补充修订案 A-3 将 `core/` 上限从 3,400 行调整到 3,500 行，`cmd/ggo/` 从 2,400 行调整到 3,700 行，五模块合计从 12,450 行调整到 13,850 行。其余三项上限、统计口径、依赖拓扑与 P1–P9 保持不变。

2026-12-28 v1.6.0 批判性审查（见 [architecture-review-v1.6.0.md](../architecture-review-v1.6.0.md)）发现五模块已压至极限（`kit` 4,100/4,100、`testkit` 950/950、`analyzer` 1,599/1,600、`cmd/ggo` 3,692/3,700、`core` 3,488/3,500），严重压缩了安全守卫、错误区分与正常排版空间。补充修订案 A-4（经项目负责人裁决批准）将五模块物理行上限适度上调为 `3,800` / `4,500` / `1,950` / `4,000` / `1,150`（五模块合计 `15,400` 行）。

### 修订案 A-6（`v2.0` 9 模块收敛、`kit/openapi` 下沉与受控 `bind.go` 偏移计划，现行口径）

在 `v2.0` 工作区收敛中，总模块数由 **24** 精简至 **9**（删除根 `.` 与 `contrib/resilience/sentinel`，将 `contrib/openapi` 下沉至 `kit/openapi`，合并 `contrib`、`contrib/obs`、`contrib/nacos` 与单一 `examples` 模块），同时为 `core/httpx/bind.go` 引入启动期尺寸校验的 `reflect.StructField.Offset` 计划（严格受限于单文件并由 `-race`、`FuzzBindAndValidate` 与 `ci_local.sh` 守卫）。**修订案 A-6** 锁定以下现行 SLOC 硬上限（`contrib` 合计上限 `8,300`，单子包 `<= 1,100`）：

| 模块 | 非测试 Go SLOC 上限 | 当前实测 | 主要用途 |
|---|---:|---:|---|
| `core/` | **4,250** | 4,215 | 跨传输契约、生命周期和 HTTP 扩展（`contract`/`spi`/`host`/`httpx`） |
| `kit/` | **6,200** | 6,084 | 客户端治理、配置、Outbox、鉴权、观测、限流熔断与 `kit/openapi` |
| `analyzer/` | **3,050** | 2,977 | `GGO001`–`GGO014` 分布式规则与工作区分析 |
| `cmd/ggo/` | **3,200** | 3,019 | 适配器生成、多服务工具、CLI 与 6 工具 MCP 服务 |
| `testkit/` | **2,050** | 1,951 | 共享契约测试 `spitest` TCK 与多传输测试助手 |
| **五模块合计** | **18,750** | **18,246** | 各模块额度独立，不能挪用 |

### 修订案 A-5（历史：SLOC 口径切换与 24 模块上限）

A-4 的物理行硬上限诱发了典型的 Goodhart 压行（删空行、删 GoDoc、超长单行拼接，曾导致 480 行超过 120 字符且 71% 导出符号缺少 GoDoc）。**修订案 A-5** 将 `scripts/check_loc.py` 统计口径切换为 **SLOC（Git 跟踪及未忽略的非测试 `.go` 文件中的非空、非注释代码行，排除 `testdata/` 与 `evals/`）**，解析器按 Go 词法忽略 `//` 行注释与 `/* ... */` 块注释，且不会误剥离解释型字符串（`"..."`）、字符字面量（`'...'`）与原始字符串（`` `...` ``）内的 `//` 或 `/*`。

历史 A-5（24 模块阶段）曾锁定上限为 `core` 4,000（实测 3,862）、`kit` 5,000（4,686）、`analyzer` 3,100（3,100）、`cmd/ggo` 3,700（3,411）、`testkit` 2,400（2,174），五模块合计 18,200（17,233）。

### v0.6-rc 历史基线

经 Stage 1/2 裁决（Ruling S1-9 / S1-10 / S1-11 / S2-6）如实修订：原 `5,500` 行目标仅按“删除旧轮子”估算，未充分计入 v0.5/v0.6 净增的 6 阶段 `host` 生命周期、统一 `spi` 契约、分片限流、熔断器与出站预算 `OutboundRoundTripper`、`Dynamic[T]` 热更新、安全 `reflect` 编译引擎、`cmd/ggo` AST/Types `map`、递归 `delta`、`new`/`gen`/`sdk` 脚手架与官方 MCP Go SDK 重写。仓库另行移除了 `examples/ruoyi/ui`（−28,428 行）与 `evals/results-v2`（−260 个跟踪文件）。

| 模块 / 层级 | v0.4 候选实测 | Stage 0 实测 | v0.6-rc 历史上限 | 净增减（vs v0.4） | v0.6-rc 实测 | 主要结构性来源 |
|---|---:|---:|---:|---:|---:|---|
| `core/` | 3,074 | 3,223 | **2,800** *(Ruling S1-9)* | −9.8% | **2,774** | 删旧 `unsafe` 引擎与 OpenAPI，净增 `contract`/`spi`/`host` 6 阶段内核与安全 `httpx` |
| `kit/` | 3,319 | 3,639 | **2,300** *(Ruling S1-11)* | −30.8% | **2,298** | 删 4 个残轮与 11 个僵尸 Config，净增 `Dynamic[T]`、`OutboundRoundTripper`、熔断器与 `Pool` |
| `analyzer/` | 2,632 | 2,626 | **1,100** | −58.3% | **1,097** | 删除死代码 `impact.go`、合并双遍加载、`ggo.json` 替代第 2 YAML 解析器、统一指令解析 |
| `cmd/ggo/` | 1,587 | 1,690 | **1,500** *(Ruling S2-6)* | −8.6% | **1,450** | 合并 3 套快照加载器、删失真 AST 扫描、改用官方 MCP Go SDK，并新增 `map`/`delta`/`new`/`gen`/`sdk`/`baseline prune` |
| `testkit/` | 551 | 551 | **350** | −36.5% | **350** | 删除孤儿 `clock.go`、精简 `assert.go` 冗余逻辑 |
| **Stage 1 四模块** | **9,576** | **10,039** | **6,550** *(Ruling S1-10/11)* | **−31.9%** | **6,519** | `core + kit + analyzer + testkit`（vs Stage 0 −35.1%） |
| **框架五模块合计** | **11,163** | **11,729** | **8,050** *(Ruling S2-6)* | **−28.6%** | **7,969** | **零删测试、零压排版、零转嫁样板**（vs Stage 0 −32.1%） |

> 若单次提交导致某模块超出上限，必须先删减等价复杂度或提交书面架构豁免说明并由项目负责人裁决。

---

## 4. 明确不做清单（Explicit Non-Goals）

1. **不自研协议栈**：不自研 HTTP/1/2/3、gRPC、WebSocket、MQTT、Kafka、Redis 协议解析器。
2. **不内置运行时反射 DI 容器**：拒绝类似运行时容器黑盒绑定；统一显式构造注入（大型项目可自选编译期 `wire`）。
3. **不强绑定单一 ORM 或迁移工具**：通过 `spi.TxManager` 兼容 `database/sql`、`sqlc`、`pgx`、`GORM`、`Ent`。
4. **不引入专有业务 DSL 或魔法代码生成**：保持 100% 惯用 Go；脚手架仅生成可读、可直接修改的标准 Go 文件。
5. **不在框架仓库维护第三方大型前端源码**：`examples/ruoyi/ui`（28,428 行）不计入框架能力，须移出并改为版本化离线拉取方案。
6. **不向领域层泄漏传输层或 SDK 类型**：`domain/` 与 `app/` 包不依赖 `httpx`、`grpc`、`nacos-sdk-go` 或具体数据库驱动。
