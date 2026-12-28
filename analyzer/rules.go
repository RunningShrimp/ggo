package analyzer

import (
	"flag"
	"go/ast"
	"go/constant"
	"go/printer"
	"go/token"
	"go/types"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
)

const (
	corePkg  = "github.com/RunningShrimp/ggo/core"
	httpxPkg = "github.com/RunningShrimp/ggo/core/httpx"
	spiPkg   = "github.com/RunningShrimp/ggo/core/spi"
)

var (
	allowRe   = regexp.MustCompile(`^//\s*ggo:allow\s+(GGO[0-9]{3})(?:$|\s|[:—-])`)
	errorType = types.Universe.Lookup("error").Type()
)

func ruleFixFor(r string) string {
	ruleFixes := map[string]string{
		"GGO001": "Import only <module>/contract (or subpackages) or allowed_shared; keep domain/app free of contrib/.",
		"GGO002": "Single Handling Rule: wrap (%w) or log once, never both in one branch.",
		"GGO003": "Remove func init() and package-level stateful deps/maps (or // ggo:allow GGO003).",
		"GGO004": "Add explicit Public(), RequireAuth(), or non-empty RequirePerm(\"<domain:action>\").",
		"GGO005": "Propagate ctx (or context.WithoutCancel(ctx), or // ggo:allow GGO005).",
		"GGO006": "Set a non-zero Timeout on http.Client (or Transport.ResponseHeaderTimeout).",
		"GGO007": "Use bounded label values (constants/route templates), not dynamic vars or URL paths.",
		"GGO008": "Use functional options returning error: NewX(opts ...Option) (*T, error).",
		"GGO009": "Avoid unsafe APIs in core subpackages and uncached type/tag reflection on hot paths.",
		"GGO010": "Declare explicit auth policy (WithMethodPolicy / Public / RequireAuth / RequirePerm) for every gRPC, Connect, or MQ handler.",
		"GGO011": "Move outbound HTTP/gRPC/Connect calls outside WithinTx; persist intent via kit/outbox inside the transaction instead.",
		"GGO012": "Replace DB write + spi.Publisher.Publish dual-write with kit/outbox.Store.Enqueue inside WithinTx and async kit/outbox.Relay.",
		"GGO013": "Use WaitGroup.Go/errgroup.Group.Go with recover() instead of bare go func(), and copy values out of *httpx.Context before spawning.",
		"GGO014": "Use bounded low-cardinality attributes (constants, enums, httpx.RoutePattern) on OTel Meter calls; put IDs on spans/logs instead.",
	}
	return ruleFixes[r]
}

func All() []*analysis.Analyzer { return DefaultConfig().analyzers() }

func (cfg Config) analyzers() []*analysis.Analyzer {
	mk := func(name string, run func(*analysis.Pass) (any, error), flags map[string]string) *analysis.Analyzer {
		var fs flag.FlagSet
		for k, v := range flags {
			fs.String(k, v, "")
		}
		return &analysis.Analyzer{Name: name, Doc: ruleFixFor(name), Requires: []*analysis.Analyzer{inspect.Analyzer}, Flags: fs, Run: run}
	}
	return []*analysis.Analyzer{
		mk("GGO001", runGGO001, map[string]string{"modules-root": cfg.ModulesRoot, "public-contracts": strings.Join(cfg.PublicContracts, ","), "allowed-shared": strings.Join(cfg.AllowedShared, ",")}),
		mk("GGO002", runGGO002, nil), mk("GGO003", runGGO003, nil), mk("GGO004", runGGO004, nil), mk("GGO005", runGGO005, nil),
		mk("GGO006", runGGO006, nil), mk("GGO007", runGGO007, nil), mk("GGO008", runGGO008, nil), mk("GGO009", runGGO009, map[string]string{"hot-packages": corePkg}),
		mk("GGO010", runGGO010, nil),
		mk("GGO011", runGGO011, nil),
		mk("GGO012", runGGO012, nil),
		mk("GGO013", runGGO013, nil),
		mk("GGO014", runGGO014, nil),
	}
}

func flagOr(pass *analysis.Pass, name, fallback string) string {
	if pass.Analyzer != nil {
		if v := pass.Analyzer.Flags.Lookup(name); v != nil {
			return v.Value.String()
		}
	}
	return fallback
}
func isTestFile(pass *analysis.Pass, f *ast.File) bool {
	tf := pass.Fset.File(f.Pos())
	return tf != nil && strings.HasSuffix(tf.Name(), "_test.go")
}
func allowIndex(pass *analysis.Pass, rule string) map[*ast.File]map[int]bool {
	idx := make(map[*ast.File]map[int]bool, len(pass.Files))
	for _, f := range pass.Files {
		m := map[int]bool{}
		for _, cg := range f.Comments {
			for _, c := range cg.List {
				if sub := allowRe.FindStringSubmatch(c.Text); len(sub) == 2 && sub[1] == rule {
					m[pass.Fset.Position(c.Pos()).Line] = true
				}
			}
		}
		idx[f] = m
	}
	return idx
}
func fileOf(pass *analysis.Pass, pos token.Pos) *ast.File {
	if i := slices.IndexFunc(pass.Files, func(f *ast.File) bool { return pos >= f.Pos() && pos <= f.End() }); i >= 0 {
		return pass.Files[i]
	}
	return nil
}
func visitProd(pass *analysis.Pass, rule string, types []ast.Node, fn func(ast.Node, map[int]bool)) {
	idx, insp := allowIndex(pass, rule), pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
	insp.Preorder(types, func(n ast.Node) {
		if f := fileOf(pass, n.Pos()); f != nil && !isTestFile(pass, f) && !isAllowed(pass, idx[f], n) {
			fn(n, idx[f])
		}
	})
}

func enclosingFuncName(pass *analysis.Pass, pos token.Pos) string {
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && pos >= fd.Pos() && pos <= fd.End() {
				if fd.Recv != nil && len(fd.Recv.List) > 0 {
					return types.TypeString(pass.TypesInfo.TypeOf(fd.Recv.List[0].Type), nil) + "." + fd.Name.Name
				}
				return fd.Name.Name
			}
		}
	}
	return ""
}
func funcObj(pass *analysis.Pass, c *ast.CallExpr) (*types.Func, *ast.SelectorExpr) {
	for fun := c.Fun; ; {
		switch f := fun.(type) {
		case *ast.ParenExpr:
			fun = f.X
		case *ast.IndexExpr:
			fun = f.X
		case *ast.IndexListExpr:
			fun = f.X
		case *ast.SelectorExpr:
			fn, _ := pass.TypesInfo.ObjectOf(f.Sel).(*types.Func)
			return fn, f
		default:
			return nil, nil
		}
	}
}
func isAllowed(pass *analysis.Pass, m map[int]bool, n ast.Node) bool {
	return m[pass.Fset.Position(n.Pos()).Line] || m[pass.Fset.Position(n.Pos()).Line-1]
}
func isPkg(fn *types.Func, pkg string, top bool) bool {
	if fn == nil || fn.Pkg() == nil || fn.Pkg().Path() != pkg {
		return false
	}
	sig, _ := fn.Type().(*types.Signature)
	return !top || sig == nil || sig.Recv() == nil
}
func modPrefix(pass *analysis.Pass, p string) string {
	if p = path.Clean(p); pass.Module != nil && p != pass.Module.Path && !strings.HasPrefix(p, pass.Module.Path+"/") {
		return path.Join(pass.Module.Path, p)
	}
	return p
}
func moduleOf(p, root string) (string, string, bool) {
	rel, ok := strings.CutPrefix(p, root+"/")
	m, s, _ := strings.Cut(rel, "/")
	return m, s, ok && rel != ""
}
func isNamed(t types.Type, pkg, name string) bool {
	if t == nil {
		return false
	}
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == pkg && n.Obj().Name() == name
}
func exprText(e ast.Expr) string {
	var sb strings.Builder
	_ = printer.Fprint(&sb, token.NewFileSet(), e)
	return sb.String()
}
func mentionsObj(pass *analysis.Pass, n ast.Node, obj types.Object) (found bool) {
	ast.Inspect(n, func(c ast.Node) bool {
		if id, ok := c.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == obj {
			found = true
		}
		return !found
	})
	return found
}
func runGGO001(pass *analysis.Pass) (any, error) {
	root := modPrefix(pass, flagOr(pass, "modules-root", DefaultConfig().ModulesRoot))
	curMod, curSub, ok := moduleOf(pass.Pkg.Path(), root)
	if !ok {
		return nil, nil
	}
	split := func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }
	contracts, shared := strings.FieldsFunc(flagOr(pass, "public-contracts", "contract"), split), strings.FieldsFunc(flagOr(pass, "allowed-shared", ""), split)
	for i, s := range shared {
		shared[i] = modPrefix(pass, s)
	}
	inDomain := curSub == "domain" || strings.HasPrefix(curSub, "domain/")
	inBiz := inDomain || curSub == "app" || strings.HasPrefix(curSub, "app/")
	isPref := func(ip, p string) bool { return ip == p || strings.HasPrefix(ip, p+"/") }
	visitProd(pass, "GGO001", []ast.Node{(*ast.ImportSpec)(nil)}, func(n ast.Node, _ map[int]bool) {
		ip, w := strings.Trim(n.(*ast.ImportSpec).Path.Value, `"`), "/"
		w += ip + "/"
		if inBiz && strings.Contains(w, "/contrib/") {
			pass.Reportf(n.Pos(), "business domain/app must not import contrib package %q", ip)
		} else if inBiz && (strings.Contains(w, "/adapter/") || strings.Contains(w, "/internal/sdk/") || isPref(ip, httpxPkg) || isPref(ip, "net/http") || isPref(ip, "database/sql") || (inDomain && isPref(ip, spiPkg))) {
			pass.Reportf(n.Pos(), "business domain/app must not import %q", ip)
		} else if other, sub, ok := moduleOf(ip, root); ok && other != curMod && !slices.ContainsFunc(shared, func(p string) bool { return isPref(ip, p) }) && !slices.ContainsFunc(contracts, func(c string) bool { return isPref(sub, c) }) {
			pass.Reportf(n.Pos(), "module %s imports implementation package of module %s (%q); only contract subpackages are allowed", curMod, other, ip)
		}
	})
	return nil, nil
}

// GGO002: single error handling (checks core/ too)
func runGGO002(pass *analysis.Pass) (any, error) {
	alIdx := allowIndex(pass, "GGO002")
	isNil := func(e ast.Expr) bool { id, ok := e.(*ast.Ident); return ok && id.Name == "nil" }
	insp := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
	insp.WithStack([]ast.Node{(*ast.IfStmt)(nil)}, func(n ast.Node, push bool, stack []ast.Node) bool {
		ifS, f := n.(*ast.IfStmt), fileOf(pass, n.Pos())
		bin, ok := ifS.Cond.(*ast.BinaryExpr)
		if !push || f == nil || isTestFile(pass, f) || isAllowed(pass, alIdx[f], ifS) || !ok || bin.Op != token.NEQ {
			return true
		}
		id, _ := bin.X.(*ast.Ident)
		if id == nil || !isNil(bin.Y) {
			if y, ok := bin.Y.(*ast.Ident); ok && isNil(bin.X) {
				id = y
			} else {
				return true
			}
		}
		errObj := pass.TypesInfo.ObjectOf(id)
		if errObj == nil || !types.Identical(errObj.Type(), errorType) {
			return true
		}
		var ft *ast.FuncType
		for _, s := range slices.Backward(stack) {
			if fd, ok := s.(*ast.FuncDecl); ok {
				ft = fd.Type
				break
			}
			if fl, ok := s.(*ast.FuncLit); ok {
				ft = fl.Type
				break
			}
		}
		named := map[types.Object]bool{}
		if ft != nil && ft.Results != nil {
			for _, rf := range ft.Results.List {
				for _, rid := range rf.Names {
					if o := pass.TypesInfo.Defs[rid]; o != nil && types.Identical(o.Type(), errorType) {
						named[o] = true
					}
				}
			}
		}
		if _, _, bad := scanErrBranch(pass, ifS.Body.List, errObj, named); bad {
			pass.Reportf(ifS.Pos(), "error is logged and returned in the same branch (Single Handling Rule violation)")
		}
		return true
	})
	return nil, nil
}

func isBlockTerminator(pass *analysis.Pass, bs []ast.Stmt) bool {
	if len(bs) == 0 {
		return false
	}
	switch last := bs[len(bs)-1].(type) {
	case *ast.ReturnStmt:
		return true
	case *ast.BranchStmt:
		return last.Tok == token.CONTINUE || last.Tok == token.BREAK
	case *ast.ExprStmt:
		if c, ok := last.X.(*ast.CallExpr); ok {
			if id, ok := c.Fun.(*ast.Ident); ok {
				return pass.TypesInfo.ObjectOf(id) == types.Universe.Lookup("panic")
			}
		}
	}
	return false
}

func scanErrBranch(pass *analysis.Pass, stmts []ast.Stmt, errObj types.Object, named map[types.Object]bool) (logged, returned, bad bool) {
	scanBlock := func(bs []ast.Stmt) {
		l, r, b := scanErrBranch(pass, bs, errObj, named)
		bad = bad || b
		if !isBlockTerminator(pass, bs) {
			logged, returned = logged || l, returned || r
		}
	}
	for _, s := range stmts {
		switch v := s.(type) {
		case *ast.BlockStmt:
			scanBlock(v.List)
		case *ast.IfStmt:
			scanBlock(v.Body.List)
			if blk, ok := v.Else.(*ast.BlockStmt); ok {
				scanBlock(blk.List)
			} else if v.Else != nil {
				scanBlock([]ast.Stmt{v.Else})
			}
		case *ast.ForStmt:
			scanBlock(v.Body.List)
		case *ast.RangeStmt:
			scanBlock(v.Body.List)
		case *ast.SwitchStmt:
			for _, cs := range v.Body.List {
				scanBlock(cs.(*ast.CaseClause).Body)
			}
		case *ast.TypeSwitchStmt:
			for _, cs := range v.Body.List {
				scanBlock(cs.(*ast.CaseClause).Body)
			}
		case *ast.SelectStmt:
			for _, cs := range v.Body.List {
				scanBlock(cs.(*ast.CommClause).Body)
			}
		case *ast.ReturnStmt:
			returned = returned || (len(v.Results) == 0 && named[errObj])
			for _, res := range v.Results {
				if id, ok := res.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == errObj {
					returned = true
				} else if c, ok := res.(*ast.CallExpr); ok && mentionsObj(pass, c, errObj) {
					if fn, _ := funcObj(pass, c); (isPkg(fn, "errors", true) && fn.Name() == "Join") || (isPkg(fn, "fmt", true) && fn.Name() == "Errorf" && len(c.Args) > 0 && strings.Contains(exprText(c.Args[0]), "%w")) {
						returned = true
					}
				}
			}
		default:
			ast.Inspect(s, func(cur ast.Node) bool {
				if _, ok := cur.(*ast.FuncLit); ok {
					return false
				}
				if c, ok := cur.(*ast.CallExpr); ok {
					if fn, _ := funcObj(pass, c); isPkg(fn, "log/slog", false) && (fn.Name() == "Error" || fn.Name() == "ErrorContext" || ((fn.Name() == "Log" || fn.Name() == "LogAttrs") && len(c.Args) >= 2 && isSlogLevelErr(pass, c.Args[1]))) {
						rb := slices.ContainsFunc(c.Args, func(a ast.Expr) bool {
							lit, ok := a.(*ast.BasicLit)
							return ok && strings.Contains(strings.ToLower(lit.Value), "rollback")
						})
						logged = logged || !rb || mentionsObj(pass, c, errObj)
					}
				}
				return true
			})
		}
	}
	return logged, returned, bad || (logged && returned)
}

func isSlogLevelErr(pass *analysis.Pass, e ast.Expr) bool {
	if sel, ok := e.(*ast.SelectorExpr); ok {
		o := pass.TypesInfo.ObjectOf(sel.Sel)
		return o != nil && o.Pkg() != nil && o.Pkg().Path() == "log/slog" && o.Name() == "LevelError"
	}
	return false
}
func runGGO003(pass *analysis.Pass) (any, error) {
	if strings.HasSuffix(pass.Pkg.Path(), ".test") {
		return nil, nil
	}
	alIdx := allowIndex(pass, "GGO003")
	for _, f := range pass.Files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && fd.Name.Name == "init" && !isAllowed(pass, alIdx[f], fd) {
				pass.Reportf(fd.Pos(), "must not declare func init()")
			} else if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.VAR {
				for _, sp := range gd.Specs {
					vs, ok := sp.(*ast.ValueSpec)
					if !ok || isAllowed(pass, alIdx[f], vs) {
						continue
					}
					for _, nm := range vs.Names {
						obj := pass.TypesInfo.Defs[nm]
						if nm.Name == "_" || obj == nil || obj.Type() == nil {
							continue
						}
						u := types.Unalias(obj.Type())
						if _, isMap := u.Underlying().(*types.Map); isMap {
							pass.Reportf(nm.Pos(), "package-level mutable map %s is not allowed", nm.Name)
							continue
						}
						if ptr, ok := u.(*types.Pointer); ok {
							u = types.Unalias(ptr.Elem())
						}
						if n, ok := u.(*types.Named); ok && n.Obj().Pkg() != nil {
							pp, tn := n.Obj().Pkg().Path(), n.Obj().Name()
							if (pp == "database/sql" && tn == "DB") || (pp == "net/http" && tn == "Client") || (strings.HasSuffix(pp, "/pgxpool") && tn == "Pool") || (strings.HasSuffix(pp, "/grpc") && tn == "ClientConn") || (strings.Contains(pp, "gorm.io/gorm") && tn == "DB") || (strings.Contains(pp, "jmoiron/sqlx") && tn == "DB") || (strings.Contains(pp, "redis") && (tn == "Client" || tn == "ClusterClient" || tn == "UniversalClient")) {
								pass.Reportf(nm.Pos(), "package-level stateful dependency %s (%s.%s) is not allowed", nm.Name, n.Obj().Pkg().Name(), tn)
							}
						}
					}
				}
			}
		}
	}
	return nil, nil
}

func isBlankConst(pass *analysis.Pass, e ast.Expr) bool {
	tv := pass.TypesInfo.Types[e]
	return tv.Value != nil && tv.Value.Kind() == constant.String && strings.TrimSpace(constant.StringVal(tv.Value)) == ""
}

func runGGO004(pass *analysis.Pass) (any, error) {
	visitProd(pass, "GGO004", []ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node, _ map[int]bool) {
		c := n.(*ast.CallExpr)
		fn, _ := funcObj(pass, c)
		if !isPkg(fn, httpxPkg, false) || !slices.Contains([]string{"Get", "Post", "Put", "Patch", "Delete", "Raw", "Mount"}, fn.Name()) {
			return
		}
		verb, patIdx, optStart := strings.ToUpper(fn.Name()), 1, 3
		if fn.Name() == "Raw" {
			verb = "ANY"
		} else if fn.Name() == "Mount" {
			patIdx, optStart = 0, 2
		}
		pat := "?"
		if len(c.Args) > patIdx {
			pat = strings.Trim(exprText(c.Args[patIdx]), "`\"")
		}
		hasAuth, emptyPerm := false, false
		chk := func(oc *ast.CallExpr) {
			if ofn, _ := funcObj(pass, oc); isPkg(ofn, httpxPkg, false) {
				if ofn.Name() == "Public" || ofn.Name() == "RequireAuth" {
					hasAuth = true
				} else if ofn.Name() == "RequirePerm" {
					bad := len(oc.Args) == 0 || slices.ContainsFunc(oc.Args, func(a ast.Expr) bool { return isBlankConst(pass, a) })
					hasAuth, emptyPerm = hasAuth || !bad, emptyPerm || bad
				}
			}
		}
		var scanArg func(ast.Expr)
		scanArg = func(e ast.Expr) {
			if a, ok := e.(*ast.CallExpr); ok {
				if id, ok := a.Fun.(*ast.Ident); ok && id.Name == "append" && pass.TypesInfo.ObjectOf(id) == types.Universe.Lookup("append") {
					for _, el := range a.Args {
						scanArg(el)
					}
					return
				}
				chk(a)
			} else if cl, ok := e.(*ast.CompositeLit); ok {
				for _, el := range cl.Elts {
					scanArg(el)
				}
			}
		}
		for i := optStart; i < len(c.Args); i++ {
			scanArg(c.Args[i])
		}
		if emptyPerm {
			pass.Reportf(c.Pos(), "endpoint %s %s has empty RequirePerm()", verb, pat)
		} else if !hasAuth {
			pass.Reportf(c.Pos(), "endpoint %s %s has no explicit auth policy option", verb, pat)
		}
	})
	return nil, nil
}
func runGGO005(pass *analysis.Pass) (any, error) {
	takesCtx := func(ft *ast.FuncType) bool {
		return ft != nil && ft.Params != nil && slices.ContainsFunc(ft.Params.List, func(pf *ast.Field) bool {
			t := pass.TypesInfo.TypeOf(pf.Type)
			return isNamed(t, "context", "Context") || isNamed(t, "net/http", "Request") || isNamed(t, httpxPkg, "Context")
		})
	}
	visitProd(pass, "GGO005", []ast.Node{(*ast.FuncDecl)(nil), (*ast.FuncLit)(nil)}, func(n ast.Node, al map[int]bool) {
		var ft *ast.FuncType
		var body *ast.BlockStmt
		name := "closure"
		if v, ok := n.(*ast.FuncDecl); ok && v.Body != nil && v.Name.Name != "main" {
			ft, body, name = v.Type, v.Body, v.Name.Name
		} else if v, ok := n.(*ast.FuncLit); ok {
			ft, body = v.Type, v.Body
		}
		if body == nil || !takesCtx(ft) {
			return
		}
		ast.Inspect(body, func(b ast.Node) bool {
			if fl, ok := b.(*ast.FuncLit); ok && takesCtx(fl.Type) {
				return false
			}
			if c, ok := b.(*ast.CallExpr); ok && !isAllowed(pass, al, c) {
				if fn, _ := funcObj(pass, c); isPkg(fn, "context", true) && (fn.Name() == "Background" || fn.Name() == "TODO") {
					pass.Reportf(c.Pos(), "context.%s breaks the context chain inside %s", fn.Name(), name)
				}
			}
			return true
		})
	})
	return nil, nil
}
func isExactNamed(t types.Type, pkg, name string) bool {
	if t == nil {
		return false
	}
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == pkg && n.Obj().Name() == name
}
func runGGO006(pass *analysis.Pass) (any, error) {
	posConst := func(e ast.Expr) bool {
		tv, ok := pass.TypesInfo.Types[e]
		return !ok || tv.Value == nil || (tv.Value.Kind() != constant.Int && tv.Value.Kind() != constant.Float) || constant.Sign(tv.Value) > 0
	}
	visitProd(pass, "GGO006", []ast.Node{(*ast.CompositeLit)(nil), (*ast.ValueSpec)(nil), (*ast.SelectorExpr)(nil), (*ast.CallExpr)(nil)}, func(n ast.Node, _ map[int]bool) {
		switch v := n.(type) {
		case *ast.CompositeLit:
			if !isNamed(pass.TypesInfo.TypeOf(v.Type), "net/http", "Client") {
				return
			}
			okT := slices.ContainsFunc(v.Elts, func(el ast.Expr) bool {
				kv, ok := el.(*ast.KeyValueExpr)
				if !ok {
					return false
				}
				if exprText(kv.Key) == "Timeout" {
					return posConst(kv.Value)
				}
				e := kv.Value
				if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
					e = u.X
				}
				tc, ok := e.(*ast.CompositeLit)
				return exprText(kv.Key) == "Transport" && ok && slices.ContainsFunc(tc.Elts, func(te ast.Expr) bool {
					tkv, ok := te.(*ast.KeyValueExpr)
					return ok && exprText(tkv.Key) == "ResponseHeaderTimeout" && posConst(tkv.Value)
				})
			})
			if !okT {
				pass.Reportf(v.Pos(), "http.Client created without a Timeout (or Transport.ResponseHeaderTimeout)")
			}
		case *ast.ValueSpec:
			if len(v.Values) == 0 && v.Type != nil && isExactNamed(pass.TypesInfo.TypeOf(v.Type), "net/http", "Client") {
				pass.Reportf(v.Pos(), "http.Client created without a Timeout (or Transport.ResponseHeaderTimeout)")
			}
		case *ast.SelectorExpr:
			if o := pass.TypesInfo.ObjectOf(v.Sel); o != nil && o.Pkg() != nil && o.Pkg().Path() == "net/http" && o.Name() == "DefaultClient" {
				pass.Reportf(v.Pos(), "http.DefaultClient has no Timeout")
			}
		case *ast.CallExpr:
			if id, ok := v.Fun.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == types.Universe.Lookup("new") && len(v.Args) == 1 && isExactNamed(pass.TypesInfo.TypeOf(v.Args[0]), "net/http", "Client") {
				pass.Reportf(v.Pos(), "http.Client created without a Timeout (or Transport.ResponseHeaderTimeout)")
			} else if fn, _ := funcObj(pass, v); isPkg(fn, "net/http", true) && slices.Contains([]string{"Get", "Post", "PostForm", "Head"}, fn.Name()) {
				pass.Reportf(v.Pos(), "http.%s uses http.DefaultClient without a Timeout", fn.Name())
			}
		}
	})
	return nil, nil
}
func isBoundedLocalVar(pass *analysis.Pass, scope ast.Node, obj *types.Var, seen map[*types.Var]bool) bool {
	if scope == nil || obj == nil || obj.IsField() || obj.Parent() == pass.Pkg.Scope() || seen[obj] {
		return false
	}
	seen[obj] = true
	assigned, ok := false, true
	isBounded := func(e ast.Expr) bool {
		e = ast.Unparen(e)
		if tv := pass.TypesInfo.Types[e]; tv.Value != nil {
			return true
		}
		if id, isID := e.(*ast.Ident); isID {
			if v, isVar := pass.TypesInfo.ObjectOf(id).(*types.Var); isVar {
				return isBoundedLocalVar(pass, scope, v, seen)
			}
		}
		return false
	}
	ast.Inspect(scope, func(n ast.Node) bool {
		if !ok {
			return false
		}
		switch s := n.(type) {
		case *ast.UnaryExpr:
			if s.Op == token.AND {
				if id, isID := ast.Unparen(s.X).(*ast.Ident); isID && pass.TypesInfo.ObjectOf(id) == obj {
					ok = false
				}
			}
		case *ast.ValueSpec:
			for i, nm := range s.Names {
				if pass.TypesInfo.Defs[nm] == obj {
					assigned = true
					if i < len(s.Values) && !isBounded(s.Values[i]) {
						ok = false
					}
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range s.Lhs {
				if id, isID := lhs.(*ast.Ident); isID && pass.TypesInfo.ObjectOf(id) == obj {
					assigned = true
					if (s.Tok != token.DEFINE && s.Tok != token.ASSIGN) || i >= len(s.Rhs) || !isBounded(s.Rhs[i]) {
						ok = false
					}
				}
			}
		case *ast.IncDecStmt:
			if id, isID := s.X.(*ast.Ident); isID && pass.TypesInfo.ObjectOf(id) == obj {
				ok = false
			}
		}
		return ok
	})
	return assigned && ok
}
func enclosingScope(pass *analysis.Pass, pos token.Pos) ast.Node {
	var best ast.Node
	for _, f := range pass.Files {
		if pos < f.Pos() || pos > f.End() {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if n == nil || pos < n.Pos() || pos > n.End() {
				return false
			}
			switch v := n.(type) {
			case *ast.FuncDecl:
				if v.Body != nil {
					best = v.Body
				}
			case *ast.FuncLit:
				best = v.Body
			}
			return true
		})
	}
	return best
}
func isHighCardinalityExpr(pass *analysis.Pass, e ast.Expr) bool {
	return isHighCardinalityIn(pass, enclosingScope(pass, e.Pos()), e)
}
func isHighCardinalityIn(pass *analysis.Pass, scope ast.Node, e ast.Expr) bool {
	e = ast.Unparen(e)
	if tv := pass.TypesInfo.Types[e]; tv.Value != nil {
		return false
	}
	switch v := e.(type) {
	case *ast.BinaryExpr:
		return v.Op == token.ADD && (isHighCardinalityIn(pass, scope, v.X) || isHighCardinalityIn(pass, scope, v.Y))
	case *ast.CallExpr:
		cf, sel := funcObj(pass, v)
		if isPkg(cf, "net/http", false) && (cf.Name() == "PathValue" || (cf.Name() == "Get" && sel != nil && isNamed(pass.TypesInfo.TypeOf(sel.X), "net/http", "Header"))) {
			return true
		}
		if isPkg(cf, "strconv", true) && slices.Contains([]string{"Itoa", "FormatInt", "FormatUint", "FormatFloat"}, cf.Name()) {
			return len(v.Args) > 0 && isHighCardinalityIn(pass, scope, v.Args[0])
		}
		if isPkg(cf, "fmt", true) && cf.Name() == "Sprintf" {
			return len(v.Args) > 1 && slices.ContainsFunc(v.Args[1:], func(a ast.Expr) bool { return isHighCardinalityIn(pass, scope, a) })
		}
	case *ast.SelectorExpr:
		u, isURL := v.X.(*ast.SelectorExpr)
		if (v.Sel.Name == "Path" && isURL && u.Sel.Name == "URL" && isNamed(pass.TypesInfo.TypeOf(u), "net/url", "URL")) ||
			((v.Sel.Name == "RequestURI" || v.Sel.Name == "Method" || v.Sel.Name == "RemoteAddr" || v.Sel.Name == "Host") && isNamed(pass.TypesInfo.TypeOf(v.X), "net/http", "Request")) {
			return true
		}
		if id, ok := v.X.(*ast.Ident); ok && (strings.EqualFold(id.Name, "req") || strings.EqualFold(id.Name, "request") || strings.HasSuffix(strings.ToLower(id.Name), "req")) {
			return true
		}
	case *ast.Ident:
		vobj, isVar := pass.TypesInfo.ObjectOf(v).(*types.Var)
		return isVar && !isBoundedLocalVar(pass, scope, vobj, map[*types.Var]bool{})
	}
	return false
}
func runGGO007(pass *analysis.Pass) (any, error) {
	visitProd(pass, "GGO007", []ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node, _ map[int]bool) {
		c := n.(*ast.CallExpr)
		fn, _ := funcObj(pass, c)
		if fn == nil || fn.Pkg() == nil || (!strings.HasSuffix(fn.Pkg().Path(), "client_golang/prometheus") && !strings.Contains(fn.Pkg().Path(), "contrib/obs/prom")) ||
			!slices.Contains([]string{"WithLabelValues", "GetMetricWithLabelValues", "MustCurryWith", "CurryWith", "GetMetricWith"}, fn.Name()) {
			return
		}
		chk := func(e ast.Expr) {
			if isHighCardinalityExpr(pass, e) {
				if call, ok := e.(*ast.CallExpr); ok {
					e = call.Fun
				}
				pass.Reportf(e.Pos(), "high-cardinality metric label (%s)", exprText(e))
			}
		}
		for _, a := range c.Args {
			els := []ast.Expr{a}
			if cl, ok := a.(*ast.CompositeLit); ok {
				els = cl.Elts
			}
			for _, el := range els {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					chk(kv.Value)
				} else {
					chk(el)
				}
			}
		}
	})
	return nil, nil
}
func runGGO008(pass *analysis.Pass) (any, error) {
	visitProd(pass, "GGO008", []ast.Node{(*ast.FuncDecl)(nil)}, func(n ast.Node, _ map[int]bool) {
		fd := n.(*ast.FuncDecl)
		if fd.Recv != nil || !ast.IsExported(fd.Name.Name) || !slices.ContainsFunc([]string{"New", "Open", "Build"}, func(pref string) bool {
			r, ok := strings.CutPrefix(fd.Name.Name, pref)
			return ok && (r == "" || (r[0] >= 'A' && r[0] <= 'Z'))
		}) {
			return
		}
		obj, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func)
		if !ok {
			return
		}
		sig := obj.Type().(*types.Signature)
		p, r, hasErr := sig.Params(), sig.Results(), false
		for i := range r.Len() {
			hasErr = hasErr || types.Identical(r.At(i).Type(), errorType)
		}
		if !hasErr {
			return
		}
		if p.Len() > 0 && sig.Variadic() && p.Len() <= 2 && types.Identical(r.At(r.Len()-1).Type(), errorType) {
			if sl, ok := p.At(p.Len() - 1).Type().(*types.Slice); ok {
				if osig, isFn := types.Unalias(sl.Elem()).Underlying().(*types.Signature); isFn && osig.Results().Len() == 1 && types.Identical(osig.Results().At(0).Type(), errorType) && (p.Len() == 1 || isNamed(p.At(0).Type(), "context", "Context")) {
					return
				}
			}
		}
		pass.Reportf(fd.Pos(), "constructor %s returns error without functional options", fd.Name.Name)
	})
	return nil, nil
}
func runGGO009(pass *analysis.Pass) (any, error) {
	hotPkgs := strings.FieldsFunc(flagOr(pass, "hot-packages", corePkg), func(r rune) bool { return r == ',' || r == ' ' || r == '\t' })
	if !slices.ContainsFunc(hotPkgs, func(p string) bool { return pass.Pkg.Path() == p || strings.HasPrefix(pass.Pkg.Path(), p+"/") }) {
		return nil, nil
	}
	reported := map[token.Pos]bool{}
	hotNames := []string{"ServeHTTP", "serve", "dispatch", "dispatchTemplate", "bind", "validate", "validateWithContext", "decodeJSON", "writeSuccess", "writeError", "writeJSONOK", "writeHealth", "handleReadyz", "Handler"}
	visitProd(pass, "GGO009", []ast.Node{(*ast.SelectorExpr)(nil), (*ast.FuncLit)(nil), (*ast.FuncDecl)(nil)}, func(n ast.Node, al map[int]bool) {
		switch v := n.(type) {
		case *ast.SelectorExpr:
			if o := pass.TypesInfo.ObjectOf(v.Sel); o != nil && o.Pkg() != nil && o.Pkg().Path() == "unsafe" && slices.Contains([]string{"Pointer", "Slice", "Add", "String", "SliceData"}, o.Name()) {
				pass.Reportf(v.Pos(), "unsafe API is not allowed in core packages (unsafe.%s)", o.Name())
			}
		case *ast.FuncLit, *ast.FuncDecl:
			var body *ast.BlockStmt
			if fl, ok := v.(*ast.FuncLit); ok {
				body = fl.Body
			} else if fd := v.(*ast.FuncDecl); fd.Body != nil {
				hot := slices.Contains(hotNames, fd.Name.Name)
				if obj, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func); !hot && ok {
					sig := obj.Type().(*types.Signature)
					for i := 0; i < sig.Params().Len() && !hot; i++ {
						hot = isNamed(sig.Params().At(i).Type(), "net/http", "Request") || isNamed(sig.Params().At(i).Type(), "net/http", "ResponseWriter")
					}
				}
				if hot {
					body = fd.Body
				}
			}
			if body == nil {
				return
			}
			ast.Inspect(body, func(cur ast.Node) bool {
				c, ok := cur.(*ast.CallExpr)
				if !ok || reported[c.Pos()] || isAllowed(pass, al, c) {
					return true
				}
				if fn, sel := funcObj(pass, c); isPkg(fn, "reflect", false) && (slices.Contains([]string{"TypeOf", "TypeFor", "NumField", "Field", "FieldByName", "MethodByName", "Implements"}, fn.Name()) ||
					((fn.Name() == "Get" || fn.Name() == "Lookup") && isNamed(pass.TypesInfo.TypeOf(sel.X), "reflect", "StructTag"))) {
					reported[c.Pos()] = true
					pass.Reportf(c.Pos(), "reflection API used on request hot path; compile binding/validation plans at startup")
				}
				return true
			})
		}
	})
	return nil, nil
}
