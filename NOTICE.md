# NOTICE — 许可归属与第三方材料

gGo 自有代码（`core/`、`kit/`、`analyzer/`、`cmd/`、`testkit/`、`examples/order`、`examples/orderkit`，以及 `docs/`、`evals/`、`scripts/` 中的自有部分）依据仓库根 [LICENSE](LICENSE)（Apache-2.0）许可，Copyright 2026 The gGo Framework Authors。

## 第三方直接依赖（go.mod require，保留原许可与归属）

| 模块 | 版本 | 许可 | 归属与来源 |
|---|---|---|---|
| golang.org/x/crypto | v0.60.0 | BSD 3-Clause | Copyright (c) The Go Authors · https://github.com/golang/crypto |
| golang.org/x/tools | v0.53.0 | BSD 3-Clause | Copyright (c) The Go Authors · https://github.com/golang/tools |
| modernc.org/sqlite | v1.34.5 | BSD 3-Clause | https://gitlab.com/cznic/sqlite （由 SQLite C 源转译，含 SQLite 原始公有领域声明） |

上述依赖的原许可文本随 Go 模块校验和一并分发，未修改。间接依赖的原许可以其各自仓库为准。

## 随仓库分发的上游材料

- `examples/ruoyi/ui/` 内含若依前端（RuoYi-Vue v3.9.2）派生代码，遵循其原 MIT 许可，原文见 `examples/ruoyi/ui/LICENSE.upstream`（1–13 行）；本仓库对上游行为的刻意偏离已在代码注释与文档中声明。

权属与维护主体核验记录见 docs/roadmap-2027.md「决策 1 已裁决」（2026-12-13）与 docs/acceptance/06-security.md。
