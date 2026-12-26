package contract

import (
	"cmp"
	"go/ast"
	"go/constant"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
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
	Tool           string              `json:"tool"`
	Count          int                 `json:"count"`
	Endpoints      []Route             `json:"endpoints"`
	Dependencies   map[string][]string `json:"dependencies,omitempty"`
	Reconciliation *Reconciliation     `json:"reconciliation,omitempty"`
	Truncated      bool                `json:"truncated,omitempty"`
}

func Map(root, filter, snap, snapRoot string) (MapReport, error) {
	rootAbs, err := filepath.Abs(cmp.Or(root, "."))
	if err != nil {
		return MapReport{}, err
	}
	pkgs, err := packages.Load(&packages.Config{
		Dir: rootAbs, Env: os.Environ(),
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedImports | packages.NeedModule,
	}, "./...")
	if err != nil {
		return MapReport{}, err
	}
	routes, deps := []Route{}, map[string][]string{}
	for _, p := range pkgs {
		if p.TypesInfo == nil || strings.HasSuffix(p.PkgPath, ".test") {
			continue
		}
		if filter != "" && !strings.Contains(p.PkgPath, filter) && !slices.ContainsFunc(p.GoFiles, func(f string) bool { return strings.Contains(relPath(rootAbs, f), filter) }) {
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
		for _, f := range p.Syntax {
			fn := p.Fset.Position(f.Pos()).Filename
			rel := relPath(rootAbs, fn)
			if strings.HasSuffix(fn, "_test.go") || (filter != "" && !strings.Contains(p.PkgPath, filter) && !strings.Contains(rel, filter)) {
				continue
			}
			ast.Inspect(f, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					if r, ok := extractRoute(p, c, groups, dyn, rel); ok {
						routes = append(routes, r)
					}
				}
				return true
			})
		}
	}
	slices.SortFunc(routes, func(a, b Route) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Method, b.Method), cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line))
	})
	rep := MapReport{Tool: "ggo-map", Count: len(routes), Endpoints: routes, Dependencies: deps}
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
			ast.Inspect(f, func(n ast.Node) bool {
				as, ok := n.(*ast.AssignStmt)
				if !ok || len(as.Lhs) != 1 || len(as.Rhs) != 1 {
					return true
				}
				c, _ := as.Rhs[0].(*ast.CallExpr)
				lhs := varObj(info, as.Lhs[0])
				if c == nil || lhs == nil || len(c.Args) == 0 {
					return true
				}
				sel := unwrapSel(c.Fun)
				if sel == nil || sel.Sel.Name != "Group" {
					return true
				}
				pfx, ok := strConst(info, c.Args[0])
				rv := varObj(info, sel.X)
				if !ok || dyn[rv] {
					dyn[lhs] = true
				} else {
					groups[lhs] = joinRoute(groups[rv], pfx)
				}
				return true
			})
		}
	}
	return groups, dyn
}

func extractRoute(p *packages.Package, c *ast.CallExpr, groups map[*types.Var]string, dyn map[*types.Var]bool, rel string) (Route, bool) {
	sel := unwrapSel(c.Fun)
	if sel == nil || len(c.Args) < 3 {
		return Route{}, false
	}
	fn, _ := p.TypesInfo.ObjectOf(sel.Sel).(*types.Func)
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != "github.com/RunningShrimp/ggo/core/httpx" {
		return Route{}, false
	}
	method, rExpr := strings.ToUpper(fn.Name()), c.Args[0]
	pat, _ := strConst(p.TypesInfo, c.Args[1])
	if fn.Name() == "Raw" {
		m, _ := strConst(p.TypesInfo, c.Args[0])
		method, rExpr = strings.ToUpper(m), sel.X
	} else if !slices.Contains([]string{"Get", "Post", "Put", "Patch", "Delete"}, fn.Name()) {
		return Route{}, false
	}
	r := Route{Method: method, Path: pat, Module: p.PkgPath, File: rel, Line: p.Fset.Position(c.Pos()).Line}
	if rv := varObj(p.TypesInfo, rExpr); dyn[rv] {
		r.Incomplete = "dynamic group prefix"
	} else if rv != nil && r.Path != "" {
		r.Path = joinRoute(groups[rv], r.Path)
	}
	for _, arg := range c.Args[3:] {
		oc, _ := arg.(*ast.CallExpr)
		if oc == nil {
			continue
		}
		osel := unwrapSel(oc.Fun)
		if osel == nil {
			continue
		}
		switch osel.Sel.Name {
		case "Public", "RequireAuth":
			r.Policy = osel.Sel.Name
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
					for _, elt := range lit.Elts {
						if kv, ok := elt.(*ast.KeyValueExpr); ok {
							if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Status" {
								if tv := p.TypesInfo.Types[kv.Value]; tv.Value != nil {
									n, _ := constant.Int64Val(tv.Value)
									ref.Status = int(n)
								}
							} else if ok && k.Name == "Code" {
								ref.Code, _ = strConst(p.TypesInfo, kv.Value)
							}
						}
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

func unwrapSel(e ast.Expr) *ast.SelectorExpr {
	for {
		switch v := e.(type) {
		case *ast.SelectorExpr:
			return v
		case *ast.IndexExpr:
			e = v.X
		case *ast.IndexListExpr:
			e = v.X
		case *ast.ParenExpr:
			e = v.X
		default:
			return nil
		}
	}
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
