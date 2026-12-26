package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/RunningShrimp/ggo/analyzer"
	"github.com/RunningShrimp/ggo/cmd/ggo/internal/contract"
)

// toolDefinitions 返回 4 个工具的确定性 Schema。
func toolDefinitions() []toolDef {
	return []toolDef{
		{
			Name:        "ggo_project_map",
			Description: "Deterministic JSON map of the gGo project tree (depth-limited, size-annotated). Use it to orient before edits.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"depth": map[string]any{"type": "integer", "minimum": 1, "maximum": 8, "description": "directory depth (default 3)"},
				},
			},
		},
		{
			Name:        "ggo_endpoint_inspect",
			Description: "AST scan of core.Get/Post/Put/Delete/Route registrations: method, pattern, auth policy, handler, file:line. Filter by substring.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"filter": map[string]any{"type": "string", "description": "substring match on pattern or handler (case-insensitive; empty = all)"},
				},
			},
		},
		{
			Name:        "ggo_check_diff",
			Description: "Run the gGo analyzer gate (diff vs git base). Returns JSON report: violations, passed flag. Non-zero exit => violations.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"mode": map[string]any{"type": "string", "enum": []string{"diff", "audit"}, "description": "gate mode (default diff)"},
					"base": map[string]any{"type": "string", "description": "git ref (default HEAD)"},
				},
			},
		},
		{
			Name:        "ggo_run_behavior_test",
			Description: "Run `go test -race` on a package pattern inside this module and return truncated deterministic output.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"target": map[string]any{"type": "string", "description": "package pattern, e.g. ./core or ./examples/order"},
				},
				"required": []string{"target"},
			},
		},
		{
			Name:        "ggo_contract_snapshot",
			Description: "Read a same-instance exported OpenAPI snapshot (written by the app own test via httptest) and list exact endpoint paths, auth scheme and required perms. Read-only: never executes the app or visits a running server. Reports stale snapshots (older than sources) and truncation explicitly instead of guessing.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"snapshot": map[string]any{"type": "string", "description": "path to the exported openapi.json snapshot"},
				},
				"required": []string{"snapshot"},
			},
		},
	}
}

// runTool 分发工具调用；错误以工具结果（isError）而非协议错误返回。
func (s *Server) runTool(name string, args json.RawMessage) (string, error) {
	var a struct {
		Depth    int    `json:"depth"`
		Filter   string `json:"filter"`
		Mode     string `json:"mode"`
		Base     string `json:"base"`
		Target   string `json:"target"`
		Snapshot string `json:"snapshot"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &a); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
	}
	switch name {
	case "ggo_project_map":
		return s.projectMap(a.Depth)
	case "ggo_endpoint_inspect":
		return s.endpointInspect(a.Filter)
	case "ggo_check_diff":
		return s.checkDiff(a.Mode, a.Base)
	case "ggo_run_behavior_test":
		return s.runBehaviorTest(a.Target)
	case "ggo_contract_snapshot":
		return s.contractSnapshot(a.Snapshot)
	default:
		return "", fmt.Errorf("unknown tool %q", name)
	}
}

type treeNode struct {
	Name     string      `json:"name"`
	Type     string      `json:"type"`
	Size     int64       `json:"size,omitempty"`
	Children []*treeNode `json:"children,omitempty"`
}

func isSkipDir(name string) bool {
	switch name {
	case ".git", ".gocache", ".gomodcache", "testdata", "node_modules", ".agent-teams", ".dsh-memory":
		return true
	}
	return false
}

// projectMap 输出深度受限、大小标注的项目树 JSON。
func (s *Server) projectMap(depth int) (string, error) {
	if depth <= 0 {
		depth = 3
	}
	if depth > 8 {
		depth = 8
	}
	root := s.opts.Root
	info, err := os.Stat(root)
	if err != nil || !info.IsDir() {
		return "", fmt.Errorf("root %q is not a directory", root)
	}
	tree := buildTree(root, filepath.Base(root), depth)
	b, err := json.MarshalIndent(tree, "", " ")
	if err != nil {
		return "", err
	}
	return truncate(string(b), s.opts.MaxChars), nil
}

func buildTree(dir, name string, depth int) *treeNode {
	node := &treeNode{Name: name, Type: "dir"}
	if depth == 0 {
		node.Children = []*treeNode{{Name: "…", Type: "truncated"}}
		return node
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return node
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir() != entries[j].IsDir() {
			return entries[i].IsDir()
		}
		return entries[i].Name() < entries[j].Name()
	})
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".go") && strings.HasSuffix(e.Name(), "_test.go") && depth <= 2 {
			continue // 深层树省略测试文件，控制 token 量
		}
		full := filepath.Join(dir, e.Name())
		if e.IsDir() {
			if isSkipDir(e.Name()) {
				continue
			}
			node.Children = append(node.Children, buildTree(full, e.Name(), depth-1))
			continue
		}
		sz := int64(0)
		if fi, err := e.Info(); err == nil {
			sz = fi.Size()
		}
		node.Children = append(node.Children, &treeNode{Name: e.Name(), Type: "file", Size: sz})
	}
	return node
}

type endpoint struct {
	Method     string `json:"method"`
	Pattern    string `json:"pattern"`
	Auth       string `json:"auth,omitempty"`
	Handler    string `json:"handler,omitempty"`
	File       string `json:"file"`
	Line       int    `json:"line"`
	Incomplete string `json:"incomplete,omitempty"`
}

// endpointInspect 用 go/ast 扫描 core.{Get,Post,Put,Delete,Route,Patch} 调用，
// 抽取 (method, pattern, auth 策略, handler, file:line)。
func (s *Server) endpointInspect(filter string) (string, error) {
	var eps []endpoint
	fset := token.NewFileSet()
	root := s.opts.Root
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if isSkipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return nil
		}
		groups, dynamic := collectGroups(f)
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel := selFromFun(call.Fun)
			if sel == nil {
				return true
			}
			fn := sel.Sel.Name
			if !isRouteFn(fn) {
				return true
			}
			ep := endpoint{Method: strings.ToUpper(fn), File: relPath(root, path)}
			// 以首个以 "/" 开头的字符串字面量实参为 pattern（对
			// r.Get("/p", h, …) 与 core.Route("GET","/p",h,…) 均成立）。
			patternIdx := -1
			for i, arg := range call.Args {
				if p := strLit(arg); strings.HasPrefix(p, "/") {
					ep.Pattern = p
					patternIdx = i
					break
				}
			}
			if patternIdx < 0 {
				return true
			}
			if (fn == "Route" || fn == "Raw") && patternIdx > 0 {
				// method 恒在 pattern 前一位实参：方法形态 r.Route("GET","/p",…)
				// 在 Args[patternIdx-1]；包级 core.Raw(r,"GET","/p",h) 的 router
				// 实参占 Args[0]，method 仍在 pattern 前一位。
				ep.Method = strings.ToUpper(strLit(call.Args[patternIdx-1]))
			}
			if hi := patternIdx + 1; hi < len(call.Args) {
				ep.Handler = exprString(call.Args[hi])
			}
			// 组前缀：仅当接收者是同文件字面量 Group 变量时拼接；动态前缀
			// 不补猜，显式标注不完整（docs/roadmap-2027.md 契约的输入边界）。
			if id, ok := sel.X.(*ast.Ident); ok {
				if pfx, lit := groups[id.Name]; lit {
					ep.Pattern = pathJoinPrefix(pfx, ep.Pattern)
				} else if dynamic[id.Name] {
					ep.Incomplete = "group prefix is dynamic; full path not inferable from AST"
				}
			}
			ep.Auth = authString(call.Args[patternIdx+1:])
			if filter == "" || strings.Contains(strings.ToLower(ep.Pattern+ep.Handler), strings.ToLower(filter)) {
				ep.Line = fset.Position(call.Pos()).Line
				eps = append(eps, ep)
			}
			return true
		})
		return nil
	})
	if err != nil {
		return "", err
	}
	sort.Slice(eps, func(i, j int) bool {
		if eps[i].File != eps[j].File {
			return eps[i].File < eps[j].File
		}
		return eps[i].Line < eps[j].Line
	})
	b, _ := json.MarshalIndent(eps, "", " ")
	return truncate(string(b), s.opts.MaxChars), nil
}

func isRouteFn(name string) bool {
	switch name {
	case "Get", "Post", "Put", "Delete", "Patch", "Route", "Raw":
		return true
	}
	return false
}

func strLit(e ast.Expr) string {
	bl, ok := e.(*ast.BasicLit)
	if !ok || !strings.HasPrefix(bl.Value, "\"") {
		return ""
	}
	v, err := strconv.Unquote(bl.Value)
	if err != nil {
		return ""
	}
	return v
}

func exprString(e ast.Expr) string {
	switch v := e.(type) {
	case *ast.Ident:
		return v.Name
	case *ast.SelectorExpr:
		return exprString(v.X) + "." + v.Sel.Name
	case *ast.CallExpr:
		return exprString(v.Fun) + "(…)"
	case *ast.BasicLit:
		return v.Value
	}
	return ""
}

func relPath(root, path string) string {
	r, err := filepath.Rel(root, path)
	if err != nil {
		return path
	}
	return filepath.ToSlash(r)
}

// selFromFun 解包显式泛型实例化（core.Route[T](…) 在 AST 里是
// IndexExpr/IndexListExpr 包住 SelectorExpr），返回内层 SelectorExpr。
func selFromFun(e ast.Expr) *ast.SelectorExpr {
	switch v := e.(type) {
	case *ast.SelectorExpr:
		return v
	case *ast.IndexExpr:
		return selFromFun(v.X)
	case *ast.IndexListExpr:
		return selFromFun(v.X)
	}
	return nil
}

// collectGroups 收集同文件 r.Group("字面量") 形态：变量名→前缀与动态
// 前缀集合；前缀非字面量时不推断，只登记 dynamic。
func collectGroups(f *ast.File) (map[string]string, map[string]bool) {
	groups := map[string]string{}
	dynamic := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		assign, ok := n.(*ast.AssignStmt)
		if !ok || len(assign.Rhs) != 1 {
			return true
		}
		call, ok := assign.Rhs[0].(*ast.CallExpr)
		if !ok {
			return true
		}
		sel := selFromFun(call.Fun)
		if sel == nil || sel.Sel.Name != "Group" || len(call.Args) == 0 {
			return true
		}
		pfx := strLit(call.Args[0])
		for _, lhs := range assign.Lhs {
			if id, ok := lhs.(*ast.Ident); ok {
				if pfx != "" {
					groups[id.Name] = pfx
				} else {
					dynamic[id.Name] = true
				}
			}
		}
		return true
	})
	return groups, dynamic
}

// authString 从端点选项实参里无损提取策略名与权限字面量；
// 非字面量实参显式标 dynamic，不补猜。
func authString(args []ast.Expr) string {
	for _, arg := range args {
		call, ok := arg.(*ast.CallExpr)
		if !ok {
			continue
		}
		name := exprString(call.Fun)
		if !strings.Contains(name, "Require") && !strings.Contains(name, "Public") && !strings.Contains(name, "Auth") {
			continue
		}
		base := name
		if i := strings.LastIndex(base, "."); i >= 0 {
			base = base[i+1:]
		}
		if base == "Public" {
			return "Public"
		}
		parts := make([]string, 0, len(call.Args))
		dynamicArg := false
		for _, a := range call.Args {
			if s := strLit(a); s != "" {
				parts = append(parts, s)
			} else {
				dynamicArg = true
			}
		}
		if dynamicArg {
			return base + "(<dynamic>)"
		}
		return base + "(" + strings.Join(parts, ",") + ")"
	}
	return ""
}

// pathJoinPrefix 拼接组前缀与路由 pattern（斜杠有无均可）。
func pathJoinPrefix(prefix, pattern string) string {
	if prefix == "" {
		return pattern
	}
	if !strings.HasSuffix(prefix, "/") && !strings.HasPrefix(pattern, "/") {
		return prefix + "/" + pattern
	}
	if strings.HasSuffix(prefix, "/") && strings.HasPrefix(pattern, "/") {
		return prefix + pattern[1:]
	}
	return prefix + pattern
}

// checkDiff 复用 analyzer.Run 输出门禁 JSON。
func (s *Server) checkDiff(mode, base string) (string, error) {
	if mode == "" {
		mode = analyzer.ModeDiff
	}
	if mode != analyzer.ModeDiff && mode != analyzer.ModeAudit {
		return "", fmt.Errorf("mode must be diff|audit")
	}
	if base == "" {
		base = "HEAD"
	}
	rep, err := analyzer.Run(analyzer.Options{
		Root: s.opts.Root, Mode: mode, DiffBase: base,
		MaxItems: 50, Now: time.Now(), ConfigPath: "",
	})
	if err != nil {
		return "", err
	}
	b, _ := json.MarshalIndent(rep, "", " ")
	return truncate(string(b), s.opts.MaxChars), nil
}

var validTestTarget = regexp.MustCompile(`^\.(/[a-zA-Z0-9._-]+)*(/\.\.\.)?$`)

func isValidTestTarget(target string) bool {
	if !validTestTarget.MatchString(target) {
		return false
	}
	parts := strings.Split(target, "/")
	for i, p := range parts {
		if i == 0 {
			continue
		}
		if p == "." || p == ".." {
			return false
		}
		if p == "..." && i != len(parts)-1 {
			return false
		}
	}
	return true
}

// runBehaviorTest 执行模块内 go test -race；目标必须在 root 内。
func (s *Server) runBehaviorTest(target string) (string, error) {
	if target == "" {
		return "", fmt.Errorf("target is required")
	}
	if !isValidTestTarget(target) {
		return "", fmt.Errorf("target must be a module-relative pattern")
	}
	timeout := time.Duration(s.opts.TestTimeout) * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	// Note: do NOT pass "--" before target; `go test` treats "--" as ending
	// flag+package parsing and forwards subsequent args to the test binary,
	// silently testing ".". isValidTestTarget already enforces leading "."
	// (strictly "." or "./..."), so target can never be parsed as a flag.
	cmd := exec.CommandContext(ctx, "go", "test", "-race", "-count=1", target)
	cmd.Dir = s.opts.Root
	cmd.Env = append(os.Environ(), "GOCACHE="+filepath.Join(s.opts.Root, ".gocache"))
	out, err := cmd.CombinedOutput()
	summary := fmt.Sprintf("$ go test -race -count=1 %s\nexit=%v\n\n%s",
		target, exitString(err), truncate(string(out), s.opts.MaxChars))
	return summary, nil
}

const maxSnapshotBytes = 8 << 20 // 8 MiB

// contractSnapshot 读取应用自有测试经 httptest 导出的同一实例 OpenAPI
// 快照（契约的输入边界：只读文件，不执行业务程序、不访问运行中的服务），
// 映射完整路径与精确权限；快照早于源码时显式报 stale，不补猜。
func (s *Server) contractSnapshot(snapshot string) (string, error) {
	if snapshot == "" {
		return "", fmt.Errorf("snapshot path is required")
	}
	rootAbs, err := filepath.Abs(s.opts.Root)
	if err != nil {
		return "", fmt.Errorf("resolve root: %w", err)
	}
	var rel string
	if filepath.IsAbs(snapshot) {
		r, err := filepath.Rel(rootAbs, filepath.Clean(snapshot))
		if err != nil || !filepath.IsLocal(r) {
			return "", fmt.Errorf("snapshot path must stay within root")
		}
		rel = r
	} else {
		rel = filepath.Clean(snapshot)
		if !filepath.IsLocal(rel) {
			return "", fmt.Errorf("snapshot path must stay within root")
		}
	}
	root, err := os.OpenRoot(rootAbs)
	if err != nil {
		return "", fmt.Errorf("open root: %w", err)
	}
	defer root.Close()
	f, err := root.Open(rel)
	if err != nil {
		return "", fmt.Errorf("read snapshot: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("stat snapshot: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("snapshot must be a regular file")
	}
	if fi.Size() > maxSnapshotBytes {
		return "", fmt.Errorf("snapshot exceeds maximum size of %d bytes", maxSnapshotBytes)
	}
	b, err := io.ReadAll(io.LimitReader(f, maxSnapshotBytes+1))
	if err != nil {
		return "", fmt.Errorf("read snapshot: %w", err)
	}
	if len(b) > maxSnapshotBytes {
		return "", fmt.Errorf("snapshot exceeds maximum size of %d bytes", maxSnapshotBytes)
	}
	var doc struct {
		Openapi string `json:"openapi"`
		Info    struct {
			Title   string `json:"title"`
			Version string `json:"version"`
		} `json:"info"`
		Paths map[string]map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return "", fmt.Errorf("parse snapshot: %w", err)
	}
	out := struct {
		Source    string          `json:"source"`
		Openapi   string          `json:"openapi,omitempty"`
		Title     string          `json:"title,omitempty"`
		Version   string          `json:"version,omitempty"`
		Stale     bool            `json:"stale"`
		StaleNote string          `json:"stale_note,omitempty"`
		Truncated bool            `json:"truncated"`
		Endpoints []snapshotEntry `json:"endpoints"`
	}{Source: snapshot, Openapi: doc.Openapi, Title: doc.Info.Title, Version: doc.Info.Version, Endpoints: []snapshotEntry{}}
	for path, methods := range doc.Paths {
		for m, raw := range methods {
			if m == "parameters" || m == "summary" || m == "description" || strings.HasPrefix(m, "x-") {
				continue
			}
			var op struct {
				Security  []map[string][]string      `json:"security"`
				Responses map[string]json.RawMessage `json:"responses"`
			}
			err := json.Unmarshal(raw, &op)
			e := snapshotEntry{Method: strings.ToUpper(m), Path: path}
			if scheme, perms, ok := contract.Security(op.Security); err == nil && ok {
				e.Scheme, e.Perms = scheme, perms
				sort.Strings(e.Perms)
			} else {
				e.Incomplete = "missing or ambiguous security requirements"
			}
			for code := range op.Responses {
				if status, err := strconv.Atoi(code); err == nil && len(code) == 3 && status >= 200 && status < 300 {
					e.SuccessCodes = append(e.SuccessCodes, code)
				}
			}
			sort.Strings(e.SuccessCodes)
			out.Endpoints = append(out.Endpoints, e)
		}
	}
	sort.Slice(out.Endpoints, func(i, j int) bool {
		if out.Endpoints[i].Path != out.Endpoints[j].Path {
			return out.Endpoints[i].Path < out.Endpoints[j].Path
		}
		return out.Endpoints[i].Method < out.Endpoints[j].Method
	})
	if newest, ok := newestSourceMod(s.opts.Root); ok && newest.After(fi.ModTime()) {
		out.Stale = true
		out.StaleNote = "snapshot is older than source files; treat the endpoint list as an expired summary (incomplete)"
	}
	b2, _ := json.MarshalIndent(out, "", " ")
	res := string(b2)
	if len(res) > s.opts.MaxChars {
		out.Truncated = true
		if b3, err := json.MarshalIndent(out, "", " "); err == nil {
			res = string(b3)
		}
		res = truncate(res, s.opts.MaxChars)
	}
	return res, nil
}

type snapshotEntry struct {
	Method       string   `json:"method"`
	Path         string   `json:"path"`
	Scheme       string   `json:"scheme,omitempty"`
	Perms        []string `json:"perms,omitempty"`
	SuccessCodes []string `json:"success_codes,omitempty"`
	Incomplete   string   `json:"incomplete,omitempty"`
}

// newestSourceMod 返回 root 下最新 .go 源文件修改时间（测试数据目录除外）。
func newestSourceMod(root string) (time.Time, bool) {
	var newest time.Time
	ok := false
	if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "testdata", ".gomodcache", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") {
			return nil
		}
		if fi, err := d.Info(); err == nil && fi.ModTime().After(newest) {
			newest = fi.ModTime()
			ok = true
		}
		return nil
	}); err != nil {
		return time.Time{}, false
	}
	return newest, ok
}

func exitString(err error) string {
	if err == nil {
		return "0"
	}
	if ee, ok := err.(*exec.ExitError); ok {
		return fmt.Sprintf("%d", ee.ExitCode())
	}
	return "error: " + err.Error()
}

// truncate 截断并标注省略量（所有文本输出的统一上限）。
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	return s[:max] + fmt.Sprintf("\n… [truncated %d more chars]", len(s)-max)
}
