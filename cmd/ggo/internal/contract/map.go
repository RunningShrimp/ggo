package contract

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/constant"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/RunningShrimp/ggo/analyzer"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/types/typeutil"
)

type ErrorRef struct {
	Status int    `json:"status,omitempty"`
	Code   string `json:"code,omitempty"`
}

type Route struct {
	Method     string     `json:"method"`
	Path       string     `json:"path"`
	Policy     string     `json:"policy,omitempty"`
	Scheme     string     `json:"scheme,omitempty"`
	Perms      []string   `json:"perms,omitempty"`
	Errors     []ErrorRef `json:"errors,omitempty"`
	Module     string     `json:"module,omitempty"`
	File       string     `json:"file,omitempty"`
	Line       int        `json:"line,omitempty"`
	Incomplete string     `json:"incomplete,omitempty"`
}

type Reconciliation struct {
	MissingInSnapshot []string `json:"missing_in_snapshot,omitempty"`
	MissingInCode     []string `json:"missing_in_code,omitempty"`
}

type MapReport struct {
	Services       []ServiceNode       `json:"services,omitempty"`
	Edges          []TopologyEdge      `json:"edges,omitempty"`
	Impact         map[string][]string `json:"impact,omitempty"`
	Tool           string              `json:"tool"`
	Count          int                 `json:"count"`
	Endpoints      []Route             `json:"endpoints"`
	Dependencies   map[string][]string `json:"dependencies,omitempty"`
	Reconciliation *Reconciliation     `json:"reconciliation,omitempty"`
	Truncated      bool                `json:"truncated,omitempty"`
}

func Map(root, filter, snap, snapRoot string, workspace bool) (MapReport, error) {
	rootAbs, err := filepath.Abs(cmp.Or(root, "."))
	if err != nil {
		return MapReport{}, err
	}
	cfg := &packages.Config{Dir: rootAbs, Env: os.Environ(), Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports | packages.NeedModule}
	patterns := []string{"./..."}
	rep := MapReport{Tool: "ggo-map", Impact: map[string][]string{}}
	nodes := map[string]*ServiceNode{}
	if workspace {
		work, mods, err := analyzer.DiscoverWorkspace(rootAbs)
		if err != nil {
			return rep, err
		}
		cfg.Dir, cfg.Env, patterns = filepath.Dir(work), append(cfg.Env, "GOWORK="+work), nil
		for _, m := range mods {
			patterns = append(patterns, filepath.Join(m.Dir, "..."))
			nodes[m.Path] = &ServiceNode{Module: m.Path}
		}
	}
	pkgs, err := packages.Load(cfg, patterns...)
	if err != nil {
		return MapReport{}, err
	}
	routes, deps := []Route{}, map[string][]string{}
	for _, p := range pkgs {
		if len(p.Errors) > 0 {
			return MapReport{}, fmt.Errorf("%s: %s", p.PkgPath, p.Errors[0].Msg)
		}
		if p.TypesInfo == nil || strings.HasSuffix(p.PkgPath, ".test") {
			continue
		}
		if filter != "" && !strings.Contains(p.PkgPath, filter) && !slices.ContainsFunc(p.GoFiles, func(f string) bool { return strings.Contains(relPath(cfg.Dir, f), filter) }) {
			continue
		}
		var node *ServiceNode
		if p.Module != nil {
			node = nodes[p.Module.Path]
			if node != nil {
				rep.Impact[p.PkgPath] = append(rep.Impact[p.PkgPath], node.Module)
			}
			for imp, dep := range p.Imports {
				if node != nil && dep.Module != nil && nodes[dep.Module.Path] != nil {
					rep.Impact[imp] = append(rep.Impact[imp], node.Module)
					rep.Impact[dep.Module.Path] = append(rep.Impact[dep.Module.Path], node.Module)
				}
				if strings.HasPrefix(imp, p.Module.Path) {
					deps[p.PkgPath] = append(deps[p.PkgPath], imp)
				}
			}
			slices.Sort(deps[p.PkgPath])
		}
		groups, dyn := collectGroups(p.Syntax, p.TypesInfo)
		for _, f := range p.Syntax {
			fn := p.Fset.Position(f.Pos()).Filename
			rel := relPath(cfg.Dir, fn)
			if strings.HasSuffix(fn, "_test.go") || (filter != "" && !strings.Contains(p.PkgPath, filter) && !strings.Contains(rel, filter)) {
				continue
			}
			for n := range ast.Preorder(f) {
				if c, ok := n.(*ast.CallExpr); ok {
					if r, ok := extractRoute(p, c, groups, dyn, rel); ok {
						routes = append(routes, r)
						if node != nil {
							node.HTTP = append(node.HTTP, r)
						}
					} else if node != nil {
						rep.scan(node, p, c, rel)
					}
				}
			}
		}
	}
	slices.SortFunc(routes, func(a, b Route) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Method, b.Method), cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line))
	})
	rep.Count, rep.Endpoints, rep.Dependencies = len(routes), routes, deps
	if workspace {
		rep.link(nodes)
	}
	if snap != "" {
		_, eps, _, err := Load(snap, LoadOptions{Root: snapRoot, RequireDeclaredSchemes: true})
		if err != nil {
			return MapReport{}, err
		}
		var codeK, snapK []string
		for _, r := range routes {
			codeK = append(codeK, r.Method+" "+r.Path)
		}
		for _, e := range eps {
			snapK = append(snapK, e.Method+" "+e.Path)
		}
		rep.Reconciliation = &Reconciliation{MissingInSnapshot: missing(codeK, snapK), MissingInCode: missing(snapK, codeK)}
	}
	return rep, nil
}

func collectGroups(files []*ast.File, info *types.Info) (map[*types.Var]string, map[*types.Var]bool) {
	groups, dyn := map[*types.Var]string{}, map[*types.Var]bool{}
	for range 3 {
		for _, f := range files {
			for n := range ast.Preorder(f) {
				as, ok := n.(*ast.AssignStmt)
				if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
					continue
				}
				c, _ := as.Rhs[0].(*ast.CallExpr)
				lhs := varObj(info, as.Lhs[0])
				if c == nil || lhs == nil || len(c.Args) == 0 {
					continue
				}
				sel, _ := ast.Unparen(c.Fun).(*ast.SelectorExpr)
				if sel == nil || sel.Sel.Name != "Group" {
					continue
				}
				pfx, ok := strConst(info, c.Args[0])
				rv := varObj(info, sel.X)
				if !ok || dyn[rv] {
					dyn[lhs] = true
				} else {
					groups[lhs] = joinRoute(groups[rv], pfx)
				}
			}
		}
	}
	return groups, dyn
}

func extractRoute(p *packages.Package, c *ast.CallExpr, groups map[*types.Var]string, dyn map[*types.Var]bool, rel string) (Route, bool) {
	fn, _ := typeutil.Callee(p.TypesInfo, c).(*types.Func)
	if len(c.Args) < 2 || fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "github.com/RunningShrimp/ggo/core/httpx" {
		return Route{}, false
	}
	method, rExpr, optStart := strings.ToUpper(fn.Name()), c.Args[0], 3
	pat, _ := strConst(p.TypesInfo, c.Args[1])
	switch fn.Name() {
	case "Raw":
		if len(c.Args) < 3 {
			return Route{}, false
		}
		sel, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
		if !ok {
			return Route{}, false
		}
		m, _ := strConst(p.TypesInfo, c.Args[0])
		method, rExpr = strings.ToUpper(m), sel.X
	case "Mount":
		sel, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
		if !ok {
			return Route{}, false
		}
		pat, _ = strConst(p.TypesInfo, c.Args[0])
		method, rExpr, optStart = "MOUNT", sel.X, 2
	case "Get", "Post", "Put", "Patch", "Delete":
		if len(c.Args) < 3 {
			return Route{}, false
		}
	default:
		return Route{}, false
	}
	r := Route{Method: method, Path: pat, Module: p.PkgPath, File: rel, Line: p.Fset.Position(c.Pos()).Line}
	if rv := varObj(p.TypesInfo, rExpr); dyn[rv] {
		r.Incomplete = "dynamic group prefix"
	} else if rv != nil && r.Path != "" {
		r.Path = joinRoute(groups[rv], r.Path)
	}
	for _, arg := range c.Args[optStart:] {
		oc, _ := arg.(*ast.CallExpr)
		if oc == nil {
			continue
		}
		osel := typeutil.Callee(p.TypesInfo, oc)
		if osel == nil {
			continue
		}
		switch osel.Name() {
		case "Public", "RequireAuth":
			r.Policy = osel.Name()
		case "RequirePerm":
			r.Policy = "RequirePerm"
			for _, pa := range oc.Args {
				if v, ok := strConst(p.TypesInfo, pa); ok {
					r.Perms = append(r.Perms, v)
				}
			}
		case "UseAuthScheme":
			if len(oc.Args) > 0 {
				r.Scheme, _ = strConst(p.TypesInfo, oc.Args[0])
			}
		case "Errors":
			for _, ea := range oc.Args {
				if lit, ok := ea.(*ast.CompositeLit); ok {
					var ref ErrorRef
					ref.Code, _ = strConst(p.TypesInfo, literalField(lit, "Code"))
					if status := p.TypesInfo.Types[literalField(lit, "Status")].Value; status != nil && status.Kind() == constant.Int {
						n, _ := constant.Int64Val(status)
						ref.Status = int(n)
					}
					r.Errors = append(r.Errors, ref)
				}
			}
		}
	}
	slices.Sort(r.Perms)
	return r, true
}

func varObj(info *types.Info, e ast.Expr) *types.Var {
	if id, ok := e.(*ast.Ident); ok {
		v, _ := info.ObjectOf(id).(*types.Var)
		return v
	}
	return nil
}

func literalField(expr ast.Expr, name string) ast.Expr {
	if lit, ok := expr.(*ast.CompositeLit); ok {
		for _, v := range lit.Elts {
			if kv, ok := v.(*ast.KeyValueExpr); ok {
				if k, ok := kv.Key.(*ast.Ident); ok && k.Name == name {
					return kv.Value
				}
			}
		}
	}
	return nil
}

func strConst(info *types.Info, e ast.Expr) (string, bool) {
	if tv := info.Types[e]; tv.Value != nil && tv.Value.Kind() == constant.String {
		return constant.StringVal(tv.Value), true
	}
	if bl, ok := e.(*ast.BasicLit); ok && strings.HasPrefix(bl.Value, `"`) {
		s, err := strconv.Unquote(bl.Value)
		return s, err == nil
	}
	return "", false
}

func joinRoute(prefix, pat string) string {
	if prefix == "" || prefix == "/" {
		return pat
	}
	if pat == "" || pat == "/" {
		return prefix
	}
	return strings.TrimRight(prefix, "/") + "/" + strings.TrimLeft(pat, "/")
}

func relPath(root, path string) string {
	if r, err := filepath.Rel(root, path); err == nil {
		return filepath.ToSlash(r)
	}
	return filepath.ToSlash(path)
}
