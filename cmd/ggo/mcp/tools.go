package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/ggo-framework/ggo/analyzer"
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
	}
}

// runTool 分发工具调用；错误以工具结果（isError）而非协议错误返回。
func (s *Server) runTool(name string, args json.RawMessage) (string, error) {
	var a struct {
		Depth  int    `json:"depth"`
		Filter string `json:"filter"`
		Mode   string `json:"mode"`
		Base   string `json:"base"`
		Target string `json:"target"`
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

var skipDirs = map[string]bool{
	".git": true, ".gocache": true, ".gomodcache": true, "testdata": true,
	"node_modules": true, ".agent-teams": true, ".dsh-memory": true,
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
			if skipDirs[e.Name()] {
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
	Method  string `json:"method"`
	Pattern string `json:"pattern"`
	Auth    string `json:"auth,omitempty"`
	Handler string `json:"handler,omitempty"`
	File    string `json:"file"`
	Line    int    `json:"line"`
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
			if skipDirs[d.Name()] {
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
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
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
			if fn == "Route" && patternIdx > 0 {
				ep.Method = strings.ToUpper(strLit(call.Args[0]))
			}
			if hi := patternIdx + 1; hi < len(call.Args) {
				ep.Handler = exprString(call.Args[hi])
			}
			for _, arg := range call.Args[patternIdx+1:] {
				if s := exprString(arg); strings.Contains(s, "Require") || strings.Contains(s, "Public") || strings.Contains(s, "Auth") {
					ep.Auth = s
				}
			}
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
	case "Get", "Post", "Put", "Delete", "Patch", "Route":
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

// runBehaviorTest 执行模块内 go test -race；目标必须在 root 内。
func (s *Server) runBehaviorTest(target string) (string, error) {
	if target == "" {
		return "", fmt.Errorf("target is required")
	}
	if strings.Contains(target, "..") || filepath.IsAbs(target) {
		return "", fmt.Errorf("target must be a module-relative pattern")
	}
	timeout := time.Duration(s.opts.TestTimeout) * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "test", "-race", "-count=1", target)
	cmd.Dir = s.opts.Root
	cmd.Env = append(os.Environ(), "GOCACHE="+filepath.Join(s.opts.Root, ".gocache"))
	out, err := cmd.CombinedOutput()
	summary := fmt.Sprintf("$ go test -race -count=1 %s\nexit=%v\n\n%s",
		target, exitString(err), truncate(string(out), s.opts.MaxChars))
	return summary, nil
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
