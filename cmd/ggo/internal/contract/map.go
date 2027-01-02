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

const httpxPkg = "github.com/RunningShrimp/ggo/core/httpx"

// ErrorRef records a status/code pair extracted from httpx.Errors(...).
type ErrorRef struct {
	Status int    `json:"status,omitempty"`
	Code   string `json:"code,omitempty"`
}

// Route describes an HTTP route extracted via AST/type inspection.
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

// Reconciliation reports drift between code routes and an OpenAPI snapshot.
type Reconciliation struct {
	MissingInSnapshot []string `json:"missing_in_snapshot,omitempty"`
	MissingInCode     []string `json:"missing_in_code,omitempty"`
}

// MapReport is the structured output of ggo map.
type MapReport struct {
	Tool           string              `json:"tool"`
	Count          int                 `json:"count"`
	Endpoints      []Route             `json:"endpoints"`
	Dependencies   map[string][]string `json:"dependencies,omitempty"`
	Reconciliation *Reconciliation     `json:"reconciliation,omitempty"`
	Truncated      bool                `json:"truncated,omitempty"`
}

// Map inspects Go packages under root (or all go.work modules when workspace is true).
func Map(root, filter, snap, snapRoot string, workspace bool) (MapReport, error) {
	rootAbs, err := filepath.Abs(cmp.Or(root, "."))
	if err != nil {
		return MapReport{}, err
	}
	mode := packages.NeedName | packages.NeedFiles | packages.NeedSyntax |
		packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports | packages.NeedModule
	cfg := &packages.Config{Dir: rootAbs, Env: os.Environ(), Mode: mode}
	patterns := []string{"./..."}
	rep := MapReport{Tool: "ggo-map"}
	if workspace {
		work, mods, err := analyzer.DiscoverWorkspace(rootAbs)
		if err != nil {
			return rep, err
		}
		cfg.Dir, cfg.Env, patterns = filepath.Dir(work), append(cfg.Env, "GOWORK="+work), nil
		for _, m := range mods {
			patterns = append(patterns, filepath.Join(m.Dir, "..."))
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
		matchFile := func(f string) bool { return strings.Contains(relPath(cfg.Dir, f), filter) }
		if filter != "" && !strings.Contains(p.PkgPath, filter) && !slices.ContainsFunc(p.GoFiles, matchFile) {
			continue
		}
		if p.Module != nil {
			for imp := range p.Imports {
				if strings.HasPrefix(imp, p.Module.Path) {
					deps[p.PkgPath] = append(deps[p.PkgPath], imp)
				}
			}
			slices.Sort(deps[p.PkgPath])
		}
		groups, dyn := collectGroups(p.Syntax, p.TypesInfo)
		optVars := collectOptVars(p.Syntax, p.TypesInfo)
		for _, f := range p.Syntax {
			fn := p.Fset.Position(f.Pos()).Filename
			rel := relPath(cfg.Dir, fn)
			if strings.HasSuffix(fn, "_test.go") ||
				(filter != "" && !strings.Contains(p.PkgPath, filter) && !strings.Contains(rel, filter)) {
				continue
			}
			for n := range ast.Preorder(f) {
				if c, ok := n.(*ast.CallExpr); ok {
					if r, ok := extractRoute(p, c, groups, dyn, optVars, rel); ok {
						routes = append(routes, r)
					}
				}
			}
		}
	}
	slices.SortFunc(routes, func(a, b Route) int {
		return cmp.Or(
			cmp.Compare(a.Path, b.Path),
			cmp.Compare(a.Method, b.Method),
			cmp.Compare(a.File, b.File),
			cmp.Compare(a.Line, b.Line),
		)
	})
	rep.Count, rep.Endpoints, rep.Dependencies = len(routes), routes, deps
	if snap != "" {
		_, eps, _, err := Load(snap, LoadOptions{Root: snapRoot, RequireDeclaredSchemes: true})
		if err != nil {
			return MapReport{}, err
		}
		var codeK, snapK []string
		for _, r := range routes {
			// Mounted handlers define their own method contracts outside OpenAPI.
			if r.Method == "MOUNT" {
				continue
			}
			codeK = append(codeK, r.Method+" "+r.Path)
		}
		for _, e := range eps {
			snapK = append(snapK, e.Method+" "+e.Path)
		}
		rep.Reconciliation = &Reconciliation{
			MissingInSnapshot: missing(codeK, snapK),
			MissingInCode:     missing(snapK, codeK),
		}
	}
	return rep, nil
}

func isGroupCall(info *types.Info, c *ast.CallExpr) (*ast.SelectorExpr, bool) {
	if c == nil || len(c.Args) == 0 {
		return nil, false
	}
	sel, _ := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if sel == nil || sel.Sel.Name != "Group" {
		return nil, false
	}
	fn, _ := typeutil.Callee(info, c).(*types.Func)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != httpxPkg {
		return nil, false
	}
	return sel, true
}

func groupPrefix(info *types.Info, e ast.Expr, groups map[*types.Var]string, dyn map[*types.Var]bool) (string, bool) {
	e = ast.Unparen(e)
	if c, ok := e.(*ast.CallExpr); ok {
		sel, ok := isGroupCall(info, c)
		if !ok {
			return "", false
		}
		base, baseDyn := groupPrefix(info, sel.X, groups, dyn)
		pfx, ok := strConst(info, c.Args[0])
		if baseDyn || !ok {
			return "", true
		}
		return joinRoute(base, pfx), false
	}
	if rv := varObj(info, e); rv != nil {
		return groups[rv], dyn[rv]
	}
	return "", false
}

func forEachSingleBinding(files []*ast.File, info *types.Info, fn func(lhs *types.Var, rhs ast.Expr)) {
	for _, f := range files {
		for n := range ast.Preorder(f) {
			switch s := n.(type) {
			case *ast.AssignStmt:
				if len(s.Lhs) == 1 && len(s.Rhs) == 1 {
					if lhs := varObj(info, s.Lhs[0]); lhs != nil {
						fn(lhs, s.Rhs[0])
					}
				}
			case *ast.ValueSpec:
				for i, nm := range s.Names {
					if i < len(s.Values) {
						if lhs := varObj(info, nm); lhs != nil {
							fn(lhs, s.Values[i])
						}
					}
				}
			}
		}
	}
}

func collectGroups(files []*ast.File, info *types.Info) (map[*types.Var]string, map[*types.Var]bool) {
	groups, dyn := map[*types.Var]string{}, map[*types.Var]bool{}
	for range 3 {
		forEachSingleBinding(files, info, func(lhs *types.Var, rhs ast.Expr) {
			c, _ := ast.Unparen(rhs).(*ast.CallExpr)
			sel, ok := isGroupCall(info, c)
			if !ok {
				return
			}
			pfx, ok := strConst(info, c.Args[0])
			base, baseDyn := groupPrefix(info, sel.X, groups, dyn)
			if !ok || baseDyn {
				dyn[lhs] = true
			} else {
				groups[lhs] = joinRoute(base, pfx)
			}
		})
	}
	return groups, dyn
}

func collectOptVars(files []*ast.File, info *types.Info) map[*types.Var][]ast.Expr {
	vars := map[*types.Var][]ast.Expr{}
	forEachSingleBinding(files, info, func(lhs *types.Var, rhs ast.Expr) {
		switch expr := ast.Unparen(rhs).(type) {
		case *ast.CompositeLit:
			vars[lhs] = expr.Elts
		case *ast.CallExpr:
			if isAppendCall(info, expr) {
				vars[lhs] = expr.Args
			}
		}
	})
	return vars
}

func isAppendCall(info *types.Info, c *ast.CallExpr) bool {
	id, ok := c.Fun.(*ast.Ident)
	if !ok || id.Name != "append" {
		return false
	}
	_, isBuiltin := info.ObjectOf(id).(*types.Builtin)
	return isBuiltin
}

func expandOpts(
	info *types.Info,
	args []ast.Expr,
	optVars map[*types.Var][]ast.Expr,
	seen map[*types.Var]bool,
) []*ast.CallExpr {
	var out []*ast.CallExpr
	for _, arg := range args {
		switch expr := ast.Unparen(arg).(type) {
		case *ast.Ident:
			if v := varObj(info, expr); v != nil && !seen[v] {
				if bound, ok := optVars[v]; ok {
					seen[v] = true
					out = append(out, expandOpts(info, bound, optVars, seen)...)
					delete(seen, v)
				}
			}
		case *ast.CallExpr:
			if isAppendCall(info, expr) {
				out = append(out, expandOpts(info, expr.Args, optVars, seen)...)
				continue
			}
			out = append(out, expr)
		case *ast.CompositeLit:
			out = append(out, expandOpts(info, expr.Elts, optVars, seen)...)
		}
	}
	return out
}

func extractRoute(
	p *packages.Package,
	c *ast.CallExpr,
	groups map[*types.Var]string,
	dyn map[*types.Var]bool,
	optVars map[*types.Var][]ast.Expr,
	rel string,
) (Route, bool) {
	fn, _ := typeutil.Callee(p.TypesInfo, c).(*types.Func)
	if len(c.Args) < 2 || fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != httpxPkg {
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
	if pfx, isDyn := groupPrefix(p.TypesInfo, rExpr, groups, dyn); isDyn {
		r.Incomplete = "dynamic group prefix"
	} else if pfx != "" && r.Path != "" {
		r.Path = joinRoute(pfx, r.Path)
	}
	for _, oc := range expandOpts(p.TypesInfo, c.Args[optStart:], optVars, map[*types.Var]bool{}) {
		osel := typeutil.Callee(p.TypesInfo, oc)
		if osel == nil || osel.Pkg() == nil || osel.Pkg().Path() != httpxPkg {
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
					tv := p.TypesInfo.Types[literalField(lit, "Status")]
					if tv.Value != nil && tv.Value.Kind() == constant.Int {
						n, _ := constant.Int64Val(tv.Value)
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
