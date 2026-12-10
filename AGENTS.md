# gGo Framework — Agent Entrypoint

> Primary source-of-truth navigation for human developers and coding agents. Keep this file concise (< 3,000 chars); move deep specs into `docs/` and mechanical rules into `analyzer/`.

## Source of Truth
- Architecture & ADRs: `docs/architecture.md`
- Core & Kit API Spec: `docs/core-api-spec.md`
- Harness, Analyzer & CLI/MCP: `docs/harness-and-boundaries.md`
- Detailed Design Specs: `docs/design/` (`01-core-internals.md`, `02-kit-enterprise-modules.md`, `03-harness-tooling-design.md`, `04-security-concurrency-perf.md`)
- Phased Roadmap & DoD: `docs/roadmap.md`

## Repository Boundaries (Hard Rules)
- `core/` MUST have zero third-party runtime dependencies (Go 1.24+ stdlib only).
- `kit/*` packages may depend only on `core/` and stdlib; avoid cross-kit tight coupling.
- `testkit/`, `analyzer/`, and `cmd/ggo/` MUST NOT leak into `core/` runtime paths.
- Never use `func init()` or mutable package-level globals for dependencies.
- All constructors with validation MUST use functional options returning `error`.
- Every HTTP endpoint MUST declare an explicit auth policy (`Public`, `RequireAuth`, or `RequirePerm`).
- Follow the Single Handling Rule for errors: either wrap and return (`%w`), or log once at the boundary — never both.
- Keep hot paths reflection-free; compile binding/validation plans at startup only.

## Standard Workflow
1. **Reproduce**: Read relevant spec in `docs/` and write or locate a failing test first.
2. **Locate**: Inspect target package and contract boundaries before editing; avoid broad blind scans.
3. **Modify**: Make minimal, idiomatic Go changes matching `docs/core-api-spec.md`.
4. **Verify**: Run full local gate before finishing; never claim pass without fresh command output.

## Minimum Verification Commands
- Unit & race tests: `go test -race ./...`
- Static vet: `go vet ./...`
- Benchmarks (when touching `core/` hot paths): `go test -bench=. -benchmem -count=6 ./core/...`
- Framework harness gate (available from Phase 2): `ggo check --mode=diff --format=json`

## RuoYi Enterprise Demo (`examples/ruoyi`)
- Eight-subsystem RuoYi backend replication (auth/user/role/menu/dept/post/dict/param/logs), SQLite-backed.
- Run example: `cd examples/ruoyi && go run . -addr :8080` (`/readyz` probe) — or `bash scripts/ruoyi-dev.sh` for one-command start/stop with pidfile + port-occupancy handling. Long-running processes must use nohup+pidfile — AI-session-spawned foreground servers get reaped when the session ends.
- Response contract (intentional deviation from upstream RuoYi): real HTTP status codes carry error classes (401/403/404/409/422); success body is `{code,msg[,rows,total,data]}` with `code=200`. Upstream RuoYi instead returns HTTP 200 + `code:500` for errors.
- Test environment: SQLite via modernc driver, WAL mode, `_pragma` DSN (see `examples/ruoyi/db.go` `openDB`, incl. busy_timeout notes).
- Before starting, check port occupancy: `lsof -iTCP:8080 -sTCP:LISTEN` — a stale IPv4 listener makes a new process silently bind IPv6-only while requests still hit the old binary.
- Dev environment trap: when default Go caches are unwritable, use `export GOCACHE="$PWD/.gocache" GOMODCACHE="$PWD/.gomodcache" GOSUMDB=off`.
- E2E reference tests: `examples/ruoyi/ruoyi_test.go`, `examples/ruoyi/frontend_test.go`; probe via `curl http://127.0.0.1:1024/dev-api/...` proxy.
- AI-friendliness evidence: `docs/ai-friendly-deep-test.md` (deep test report).

## Applicable Skills
- Go Core: `golang-design-patterns`, `golang-project-layout`, `golang-error-handling`, `golang-concurrency`, `golang-performance`, `golang-observability`, `golang-security`, `golang-context`, `golang-safety`, `golang-database`, `golang-cli`, `golang-testing`.
- Harness & MCP: `eval-harness`, `go-mcp-server-generator`.
