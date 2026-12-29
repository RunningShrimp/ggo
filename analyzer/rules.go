package analyzer

import (
	"bytes"
	"flag"
	"go/ast"
	"go/constant"
	"go/printer"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/ast/inspector"
	"golang.org/x/tools/go/types/typeutil"
)

const (
	corePkg  = "github.com/RunningShrimp/ggo/core"
	httpxPkg = "github.com/RunningShrimp/ggo/core/httpx"
	spiPkg   = "github.com/RunningShrimp/ggo/core/spi"
)

var (
	allowRe          = regexp.MustCompile(`^//\s*ggo:allow\s+(GGO[0-9]{3})(?:\s*[:—-]+\s*|\s+)([^:\s—-].*)$`)
	errorType        = types.Universe.Lookup("error").Type()
	bizBadSubstrings = []string{"/adapter/", "/adapters/", "/internal/sdk/", "/pgxpool/", "/go-redis/"}
	bizBadPrefixes   = []string{
		httpxPkg, "net/http", "database/sql", "google.golang.org/grpc",
		moduleRoot + "kit/data", moduleRoot + "kit/client", corePkg + "/host",
	}
	forbiddenGlobals = []struct {
		match string
		mode  uint8 // 0=exact, 1=suffix, 2=contains
		names []string
	}{
		{"database/sql", 0, []string{"DB"}},
		{"net/http", 0, []string{"Client"}},
		{"sync", 0, []string{"Map"}},
		{httpxPkg, 0, []string{"Server"}},
		{corePkg + "/host", 0, []string{"Host"}},
		{"/pgxpool", 1, []string{"Pool"}},
		{"/grpc", 1, []string{"ClientConn"}},
		{"gorm.io/gorm", 2, []string{"DB"}},
		{"jmoiron/sqlx", 2, []string{"DB"}},
		{"redis", 2, []string{"Client", "ClusterClient", "UniversalClient"}},
		{"nats-io/nats.go", 2, []string{"Conn"}},
		{"franz-go/pkg/kgo", 2, []string{"Client"}},
		{"etcd/client/v3", 2, []string{"Client"}},
	}
)

type allowSet struct {
	sameLine   map[int]bool
	standalone map[int]bool
}

type funcTarget struct {
	fn  *types.Func
	sel *ast.SelectorExpr
}

func ruleFixFor(r string) string {
	switch r {
	case "GGO001":
		return "Import only <module>/contract (or subpackages) or allowed_shared; keep domain/app free of contrib/."
	case "GGO002":
		return "Single Handling Rule: wrap (%w) or log once, never both in one branch."
	case "GGO003":
		return "Remove func init(), var _ call initializers, and package-level stateful deps/maps."
	case "GGO004":
		return "Add explicit Public(), RequireAuth(), or non-empty RequirePerm(\"<domain:action>\")."
	case "GGO005":
		return "Propagate ctx (or context.WithoutCancel(ctx), or // ggo:allow GGO005 <reason>)."
	case "GGO006":
		return "Set a non-zero Timeout on http.Client (or Transport.ResponseHeaderTimeout)."
	case "GGO007":
		return "Use bounded label values (constants/route templates), not dynamic vars or URL paths."
	case "GGO008":
		return "Use functional options returning error: NewX(opts ...Option) (*T, error)."
	case "GGO009":
		return "Avoid unsafe APIs in core subpackages and uncached type/tag reflection on hot paths."
	case "GGO010":
		return "Declare explicit auth policy for every gRPC, Connect, or MQ handler."
	case "GGO011":
		return "Move outbound HTTP/gRPC/Connect calls outside WithinTx; use kit/outbox inside the transaction."
	case "GGO012":
		return "Replace DB write + spi.Publisher.Publish dual-write with kit/outbox.Store.Enqueue inside WithinTx."
	case "GGO013":
		return "Use WaitGroup.Go/errgroup.Group.Go with recover() and avoid capturing http.ResponseWriter/*http.Request."
	case "GGO014":
		return "Use bounded low-cardinality attributes (constants, enums, httpx.RoutePattern) on OTel Meter calls."
	default:
		return ""
	}
}

// All returns the full set of analyzers configured with DefaultConfig.
func All() []*analysis.Analyzer { return DefaultConfig().analyzers() }

func (cfg Config) analyzers() []*analysis.Analyzer {
	mk := func(name string, run func(*analysis.Pass) (any, error), flags map[string]string) *analysis.Analyzer {
		var fs flag.FlagSet
		for k, v := range flags {
			fs.String(k, v, "")
		}
		return &analysis.Analyzer{
			Name: name, Doc: ruleFixFor(name), Requires: []*analysis.Analyzer{inspect.Analyzer}, Flags: fs, Run: run,
		}
	}
	g1Flags := map[string]string{
		"modules-root":     cfg.ModulesRoot,
		"public-contracts": strings.Join(cfg.PublicContracts, ","),
		"allowed-shared":   strings.Join(cfg.AllowedShared, ","),
	}
	g9Flags := map[string]string{"hot-packages": corePkg}
	return []*analysis.Analyzer{
		mk("GGO001", runGGO001, g1Flags), mk("GGO002", runGGO002, nil),
		mk("GGO003", runGGO003, nil), mk("GGO004", runGGO004, nil),
		mk("GGO005", runGGO005, nil), mk("GGO006", runGGO006, nil),
		mk("GGO007", runGGO007, nil), mk("GGO008", runGGO008, nil),
		mk("GGO009", runGGO009, g9Flags), mk("GGO010", runGGO010, nil),
		mk("GGO011", runGGO011, nil), mk("GGO012", runGGO012, nil),
		mk("GGO013", runGGO013, nil), mk("GGO014", runGGO014, nil),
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

func allowIndex(pass *analysis.Pass, rule string) map[*ast.File]allowSet {
	idx := make(map[*ast.File]allowSet, len(pass.Files))
	type pending struct{ line, col int }
	for _, f := range pass.Files {
		set := allowSet{sameLine: map[int]bool{}, standalone: map[int]bool{}}
		var hits []pending
		for _, cg := range f.Comments {
			for _, c := range cg.List {
				if sub := allowRe.FindStringSubmatch(c.Text); len(sub) == 3 && sub[1] == rule {
					pos := pass.Fset.Position(c.Pos())
					set.sameLine[pos.Line] = true
					hits = append(hits, pending{pos.Line, pos.Column})
				}
			}
		}
		if len(hits) > 0 {
			if tf := pass.Fset.File(f.Pos()); tf != nil {
				if data, err := os.ReadFile(tf.Name()); err == nil {
					lines := bytes.Split(data, []byte("\n"))
					for _, h := range hits {
						if h.line >= 1 && h.line <= len(lines) && h.col >= 1 && h.col-1 <= len(lines[h.line-1]) {
							if len(bytes.TrimSpace(lines[h.line-1][:h.col-1])) == 0 {
								set.standalone[h.line] = true
							}
						}
					}
				}
			}
		}
		idx[f] = set
	}
	return idx
}

func isAllowed(pass *analysis.Pass, a allowSet, n ast.Node) bool {
	line := pass.Fset.Position(n.Pos()).Line
	return a.sameLine[line] || a.standalone[line-1]
}

func fileOf(pass *analysis.Pass, pos token.Pos) *ast.File {
	i := slices.IndexFunc(pass.Files, func(f *ast.File) bool { return pos >= f.Pos() && pos <= f.End() })
	if i >= 0 {
		return pass.Files[i]
	}
	return nil
}

func visitProd(pass *analysis.Pass, rule string, nodes []ast.Node, fn func(ast.Node, allowSet)) {
	idx, insp := allowIndex(pass, rule), pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
	insp.Preorder(nodes, func(n ast.Node) {
		if f := fileOf(pass, n.Pos()); f != nil && !isTestFile(pass, f) && !isAllowed(pass, idx[f], n) {
			fn(n, idx[f])
		}
	})
}

func enclosingFuncName(pass *analysis.Pass, pos token.Pos) string {
	if fd := enclosingFuncDecl(pass, pos); fd != nil {
		if fd.Recv != nil && len(fd.Recv.List) > 0 {
			return types.TypeString(pass.TypesInfo.TypeOf(fd.Recv.List[0].Type), nil) + "." + fd.Name.Name
		}
		return fd.Name.Name
	}
	return ""
}

func enclosingFuncDecl(pass *analysis.Pass, pos token.Pos) *ast.FuncDecl {
	if f := fileOf(pass, pos); f != nil {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && pos >= fd.Pos() && pos <= fd.End() {
				return fd
			}
		}
	}
	return nil
}

func enclosingScope(pass *analysis.Pass, pos token.Pos) ast.Node {
	var best ast.Node
	if f := fileOf(pass, pos); f != nil {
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

func unwrapCallFun(e ast.Expr) (ast.Expr, *ast.SelectorExpr) {
	for {
		switch f := e.(type) {
		case *ast.ParenExpr:
			e = f.X
		case *ast.IndexExpr:
			e = f.X
		case *ast.IndexListExpr:
			e = f.X
		case *ast.SelectorExpr:
			return f, f
		default:
			return f, nil
		}
	}
}

func isAppendCall(pass *analysis.Pass, e ast.Expr) (*ast.CallExpr, bool) {
	c, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return nil, false
	}
	id, ok := c.Fun.(*ast.Ident)
	return c, ok && id.Name == "append" && pass.TypesInfo.ObjectOf(id) == types.Universe.Lookup("append")
}

func resolveVarExprs(pass *analysis.Pass, obj *types.Var) (exprs []ast.Expr, overwrites int) {
	if obj == nil || obj.IsField() {
		return nil, 0
	}
	checkVal := func(rhs ast.Expr) {
		exprs = append(exprs, rhs)
		if ac, ok := isAppendCall(pass, rhs); !ok || len(ac.Args) == 0 {
			overwrites++
		} else if id, ok := ast.Unparen(ac.Args[0]).(*ast.Ident); !ok || pass.TypesInfo.ObjectOf(id) != obj {
			overwrites++
		}
	}
	scan := func(root ast.Node) {
		ast.Inspect(root, func(n ast.Node) bool {
			switch s := n.(type) {
			case *ast.ValueSpec:
				for i, nm := range s.Names {
					if pass.TypesInfo.Defs[nm] == obj && i < len(s.Values) {
						checkVal(s.Values[i])
					}
				}
			case *ast.AssignStmt:
				if (s.Tok != token.DEFINE && s.Tok != token.ASSIGN) || len(s.Lhs) != len(s.Rhs) {
					return true
				}
				for i, lhs := range s.Lhs {
					if id, ok := ast.Unparen(lhs).(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == obj {
						checkVal(s.Rhs[i])
					}
				}
			}
			return true
		})
	}
	if obj.Parent() == pass.Pkg.Scope() {
		for _, f := range pass.Files {
			for _, d := range f.Decls {
				if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.VAR {
					scan(gd)
				}
			}
		}
		return exprs, overwrites
	}
	if fd := enclosingFuncDecl(pass, obj.Pos()); fd != nil && fd.Body != nil {
		scan(fd.Body)
	} else if f := fileOf(pass, obj.Pos()); f != nil {
		for _, d := range f.Decls {
			if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.VAR && obj.Pos() >= gd.Pos() && obj.Pos() <= gd.End() {
				scan(gd)
			}
		}
	}
	return exprs, overwrites
}

func resolveFuncExpr(pass *analysis.Pass, e ast.Expr, seen map[*types.Var]bool) ([]funcTarget, bool) {
	fun, sel := unwrapCallFun(e)
	var obj types.Object
	switch f := fun.(type) {
	case *ast.Ident:
		obj = pass.TypesInfo.ObjectOf(f)
	case *ast.SelectorExpr:
		obj = pass.TypesInfo.ObjectOf(f.Sel)
	default:
		return nil, false
	}
	if fn, ok := obj.(*types.Func); ok {
		return []funcTarget{{fn: fn, sel: sel}}, true
	}
	v, ok := obj.(*types.Var)
	if !ok || seen[v] {
		return nil, false
	}
	seen[v] = true
	rhs, _ := resolveVarExprs(pass, v)
	if len(rhs) == 0 {
		return nil, false
	}
	var out []funcTarget
	complete := true
	for _, r := range rhs {
		ts, ok := resolveFuncExpr(pass, r, seen)
		complete = complete && ok
		out = append(out, ts...)
	}
	return out, complete && len(out) > 0
}

func funcTargets(pass *analysis.Pass, c *ast.CallExpr) []funcTarget {
	_, sel := unwrapCallFun(c.Fun)
	obj := typeutil.Callee(pass.TypesInfo, c)
	if fn, ok := obj.(*types.Func); ok {
		return []funcTarget{{fn: fn, sel: sel}}
	}
	if _, ok := obj.(*types.Var); ok {
		ts, _ := resolveFuncExpr(pass, c.Fun, map[*types.Var]bool{})
		return ts
	}
	return nil
}

func funcObj(pass *analysis.Pass, c *ast.CallExpr) (*types.Func, *ast.SelectorExpr) {
	ts := funcTargets(pass, c)
	if len(ts) == 1 {
		return ts[0].fn, ts[0].sel
	}
	return nil, nil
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

func isExactNamed(t types.Type, pkg, name string) bool {
	if t == nil {
		return false
	}
	n, ok := types.Unalias(t).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == pkg && n.Obj().Name() == name
}

func exprText(e ast.Expr) string {
	var sb strings.Builder
	_ = printer.Fprint(&sb, token.NewFileSet(), e)
	return sb.String()
}

func mentionsAnyObj(pass *analysis.Pass, n ast.Node, objs map[types.Object]bool) (found bool) {
	ast.Inspect(n, func(c ast.Node) bool {
		if id, ok := c.(*ast.Ident); ok && objs[pass.TypesInfo.ObjectOf(id)] {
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
	contracts := strings.FieldsFunc(flagOr(pass, "public-contracts", "contract"), split)
	shared := strings.FieldsFunc(flagOr(pass, "allowed-shared", ""), split)
	for i, s := range shared {
		shared[i] = modPrefix(pass, s)
	}
	inDomain := curSub == "domain" || strings.HasPrefix(curSub, "domain/")
	inBiz := inDomain || curSub == "app" || strings.HasPrefix(curSub, "app/")
	isPref := func(ip, p string) bool { return ip == p || strings.HasPrefix(ip, p+"/") }
	visitProd(pass, "GGO001", []ast.Node{(*ast.ImportSpec)(nil)}, func(n ast.Node, _ allowSet) {
		ip := strings.Trim(n.(*ast.ImportSpec).Path.Value, `"`)
		if slices.ContainsFunc(shared, func(p string) bool { return isPref(ip, p) }) {
			return
		}
		w := "/" + ip + "/"
		badBiz := slices.ContainsFunc(bizBadSubstrings, func(s string) bool { return strings.Contains(w, s) }) ||
			slices.ContainsFunc(bizBadPrefixes, func(p string) bool { return isPref(ip, p) }) ||
			(inDomain && isPref(ip, spiPkg))
		if inBiz && strings.Contains(w, "/contrib/") {
			pass.Reportf(n.Pos(), "business domain/app must not import contrib package %q", ip)
		} else if inBiz && badBiz {
			pass.Reportf(n.Pos(), "business domain/app must not import %q", ip)
		} else if other, sub, ok := moduleOf(ip, root); ok && other != curMod &&
			!slices.ContainsFunc(contracts, func(c string) bool { return isPref(sub, c) }) {
			pass.Reportf(n.Pos(), "module %s imports implementation package of module %s (%q); only contract allowed",
				curMod, other, ip)
		}
	})
	return nil, nil
}

func extractErrCmp(pass *analysis.Pass, e ast.Expr, op, joinOp token.Token) types.Object {
	isNil := func(x ast.Expr) bool { id, ok := ast.Unparen(x).(*ast.Ident); return ok && id.Name == "nil" }
	e = ast.Unparen(e)
	bin, ok := e.(*ast.BinaryExpr)
	if !ok {
		return nil
	}
	if bin.Op == joinOp {
		if o := extractErrCmp(pass, bin.X, op, joinOp); o != nil {
			return o
		}
		return extractErrCmp(pass, bin.Y, op, joinOp)
	}
	if bin.Op != op {
		return nil
	}
	id, _ := ast.Unparen(bin.X).(*ast.Ident)
	if id == nil || !isNil(bin.Y) {
		if y, ok := ast.Unparen(bin.Y).(*ast.Ident); ok && isNil(bin.X) {
			id = y
		} else {
			return nil
		}
	}
	obj := pass.TypesInfo.ObjectOf(id)
	if obj == nil || !types.Identical(obj.Type(), errorType) {
		return nil
	}
	return obj
}

func namedErrReturns(pass *analysis.Pass, stack []ast.Node) map[types.Object]bool {
	named := map[types.Object]bool{}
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
	if ft != nil && ft.Results != nil {
		for _, rf := range ft.Results.List {
			for _, rid := range rf.Names {
				if o := pass.TypesInfo.Defs[rid]; o != nil && types.Identical(o.Type(), errorType) {
					named[o] = true
				}
			}
		}
	}
	return named
}

// GGO002 checks the Single Handling Rule across all packages, including core/.
func runGGO002(pass *analysis.Pass) (any, error) {
	alIdx := allowIndex(pass, "GGO002")
	insp := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
	insp.WithStack([]ast.Node{(*ast.IfStmt)(nil)}, func(n ast.Node, push bool, stack []ast.Node) bool {
		ifS, f := n.(*ast.IfStmt), fileOf(pass, n.Pos())
		if !push || f == nil || isTestFile(pass, f) || isAllowed(pass, alIdx[f], ifS) {
			return true
		}
		named := namedErrReturns(pass, stack)
		if errObj := extractErrCmp(pass, ifS.Cond, token.NEQ, token.LAND); errObj != nil {
			wrapped := map[types.Object]bool{errObj: true}
			if _, _, bad := scanErrBranch(pass, ifS.Body.List, errObj, named, wrapped); bad {
				pass.Reportf(ifS.Pos(), "error is logged and returned in the same branch (Single Handling Rule violation)")
			}
			return true
		}
		if errObj := extractErrCmp(pass, ifS.Cond, token.EQL, token.LOR); errObj != nil &&
			isBlockTerminator(pass, ifS.Body.List) {
			wrapped := map[types.Object]bool{errObj: true}
			var tail []ast.Stmt
			if blk, ok := ifS.Else.(*ast.BlockStmt); ok {
				tail = blk.List
			} else if ifS.Else != nil {
				tail = []ast.Stmt{ifS.Else}
			} else if len(stack) >= 2 {
				if blk, ok := stack[len(stack)-2].(*ast.BlockStmt); ok {
					if i := slices.Index(blk.List, ast.Stmt(ifS)); i >= 0 {
						tail = blk.List[i+1:]
					}
				}
			}
			if len(tail) > 0 {
				if _, _, bad := scanErrBranch(pass, tail, errObj, named, wrapped); bad {
					pass.Reportf(ifS.Pos(), "error is logged and returned in the same branch (Single Handling Rule violation)")
				}
			}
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

func isErrWrapExpr(pass *analysis.Pass, e ast.Expr, wrapped map[types.Object]bool) bool {
	e = ast.Unparen(e)
	if id, ok := e.(*ast.Ident); ok {
		return wrapped[pass.TypesInfo.ObjectOf(id)]
	}
	c, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	fn, sel := funcObj(pass, c)
	if isPkg(fn, "errors", true) && fn.Name() == "Join" {
		return mentionsAnyObj(pass, c, wrapped)
	}
	if isPkg(fn, "fmt", true) && fn.Name() == "Errorf" && len(c.Args) > 0 &&
		strings.Contains(exprText(c.Args[0]), "%w") {
		return mentionsAnyObj(pass, c, wrapped)
	}
	if fn != nil && sel != nil && fn.Signature().Recv() != nil &&
		isNamed(fn.Signature().Recv().Type(), corePkg+"/contract", "Error") {
		if fn.Name() == "WithCause" && len(c.Args) == 1 {
			return isErrWrapExpr(pass, c.Args[0], wrapped)
		}
		return isErrWrapExpr(pass, sel.X, wrapped)
	}
	return false
}

func isSlogErrCall(pass *analysis.Pass, c *ast.CallExpr, fn *types.Func) bool {
	if !isPkg(fn, "log/slog", false) {
		return false
	}
	if fn.Name() == "Error" || fn.Name() == "ErrorContext" {
		return true
	}
	if (fn.Name() == "Log" || fn.Name() == "LogAttrs") && len(c.Args) >= 2 {
		if sel, ok := c.Args[1].(*ast.SelectorExpr); ok {
			o := pass.TypesInfo.ObjectOf(sel.Sel)
			return o != nil && o.Pkg() != nil && o.Pkg().Path() == "log/slog" && o.Name() == "LevelError"
		}
	}
	return false
}

func scanErrBranch(
	pass *analysis.Pass,
	stmts []ast.Stmt,
	errObj types.Object,
	named, wrapped map[types.Object]bool,
) (logged, returned, bad bool) {
	scanBlock := func(bs []ast.Stmt) {
		l, r, b := scanErrBranch(pass, bs, errObj, named, maps.Clone(wrapped))
		bad = bad || b
		if !isBlockTerminator(pass, bs) {
			logged, returned = logged || l, returned || r
		}
	}
	trackAssign := func(lhs ast.Expr, rhs ast.Expr) bool {
		id, ok := ast.Unparen(lhs).(*ast.Ident)
		if !ok {
			return true
		}
		o := pass.TypesInfo.ObjectOf(id)
		if o == nil {
			return true
		}
		if o == errObj {
			return false
		}
		if isErrWrapExpr(pass, rhs, wrapped) {
			wrapped[o] = true
		} else {
			delete(wrapped, o)
		}
		return true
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
				returned = returned || isErrWrapExpr(pass, res, wrapped)
			}
		default:
			if as, ok := s.(*ast.AssignStmt); ok && len(as.Lhs) == len(as.Rhs) {
				for i := range as.Lhs {
					if !trackAssign(as.Lhs[i], as.Rhs[i]) {
						return logged, returned, bad || (logged && returned)
					}
				}
			} else if ds, ok := s.(*ast.DeclStmt); ok {
				if gd, ok := ds.Decl.(*ast.GenDecl); ok {
					for _, sp := range gd.Specs {
						if vs, ok := sp.(*ast.ValueSpec); ok {
							for i, nm := range vs.Names {
								if i < len(vs.Values) && !trackAssign(nm, vs.Values[i]) {
									return logged, returned, bad || (logged && returned)
								}
							}
						}
					}
				}
			}
			ast.Inspect(s, func(cur ast.Node) bool {
				if _, ok := cur.(*ast.FuncLit); ok {
					return false
				}
				if c, ok := cur.(*ast.CallExpr); ok {
					if fn, _ := funcObj(pass, c); isSlogErrCall(pass, c, fn) && mentionsAnyObj(pass, c, wrapped) {
						logged = true
					}
				}
				return true
			})
		}
	}
	return logged, returned, bad || (logged && returned)
}

func isForbiddenGlobal(pp, tn string) bool {
	for _, g := range forbiddenGlobals {
		var hit bool
		switch g.mode {
		case 0:
			hit = pp == g.match
		case 1:
			hit = strings.HasSuffix(pp, g.match)
		default:
			hit = strings.Contains(pp, g.match)
		}
		if hit && slices.Contains(g.names, tn) {
			return true
		}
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
				continue
			}
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, sp := range gd.Specs {
				vs, ok := sp.(*ast.ValueSpec)
				if !ok || isAllowed(pass, alIdx[f], vs) {
					continue
				}
				for i, nm := range vs.Names {
					if nm.Name == "_" {
						if i < len(vs.Values) {
							if c, ok := ast.Unparen(vs.Values[i]).(*ast.CallExpr); ok && !pass.TypesInfo.Types[c.Fun].IsType() {
								pass.Reportf(nm.Pos(), "package-level var _ call initializer is not allowed")
							}
						}
						continue
					}
					obj := pass.TypesInfo.Defs[nm]
					if obj == nil || obj.Type() == nil {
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
					if n, ok := u.(*types.Named); ok && n.Obj().Pkg() != nil &&
						isForbiddenGlobal(n.Obj().Pkg().Path(), n.Obj().Name()) {
						pass.Reportf(nm.Pos(), "package-level stateful dependency %s (%s.%s) is not allowed",
							nm.Name, n.Obj().Pkg().Name(), n.Obj().Name())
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
	verbs := []string{"Get", "Post", "Put", "Patch", "Delete", "Raw", "Mount"}
	visitProd(pass, "GGO004", []ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node, _ allowSet) {
		c := n.(*ast.CallExpr)
		fn, _ := funcObj(pass, c)
		if !isPkg(fn, httpxPkg, false) || !slices.Contains(verbs, fn.Name()) {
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
		seen := map[*types.Var]bool{}
		chk := func(oc *ast.CallExpr) {
			if ofn, _ := funcObj(pass, oc); isPkg(ofn, httpxPkg, false) {
				if ofn.Name() == "Public" || ofn.Name() == "RequireAuth" {
					hasAuth = true
				} else if ofn.Name() == "RequirePerm" {
					bad := len(oc.Args) == 0 || slices.ContainsFunc(oc.Args, func(a ast.Expr) bool {
						return isBlankConst(pass, a)
					})
					hasAuth, emptyPerm = hasAuth || !bad, emptyPerm || bad
				}
			}
		}
		var scanArg func(ast.Expr)
		scanArg = func(e ast.Expr) {
			e = ast.Unparen(e)
			if ac, ok := isAppendCall(pass, e); ok {
				for _, el := range ac.Args {
					scanArg(el)
				}
			} else if a, ok := e.(*ast.CallExpr); ok {
				chk(a)
			} else if cl, ok := e.(*ast.CompositeLit); ok {
				for _, el := range cl.Elts {
					scanArg(el)
				}
			} else if id, ok := e.(*ast.Ident); ok {
				if v, ok := pass.TypesInfo.ObjectOf(id).(*types.Var); ok && !seen[v] {
					seen[v] = true
					if rhs, overwrites := resolveVarExprs(pass, v); overwrites <= 1 {
						for _, r := range rhs {
							scanArg(r)
						}
					}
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
			return isNamed(t, "context", "Context") || isNamed(t, "net/http", "Request")
		})
	}
	visitProd(pass, "GGO005", []ast.Node{(*ast.FuncDecl)(nil), (*ast.FuncLit)(nil)}, func(n ast.Node, al allowSet) {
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
				if fn, _ := funcObj(pass, c); isPkg(fn, "context", true) &&
					(fn.Name() == "Background" || fn.Name() == "TODO") {
					pass.Reportf(c.Pos(), "context.%s breaks the context chain inside %s", fn.Name(), name)
				}
			}
			return true
		})
	})
	return nil, nil
}

func runGGO006(pass *analysis.Pass) (any, error) {
	posConst := func(e ast.Expr) bool {
		tv, ok := pass.TypesInfo.Types[e]
		return !ok || tv.Value == nil ||
			(tv.Value.Kind() != constant.Int && tv.Value.Kind() != constant.Float) ||
			constant.Sign(tv.Value) > 0
	}
	nodes := []ast.Node{
		(*ast.CompositeLit)(nil), (*ast.ValueSpec)(nil), (*ast.SelectorExpr)(nil), (*ast.CallExpr)(nil),
	}
	visitProd(pass, "GGO006", nodes, func(n ast.Node, _ allowSet) {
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
			o := pass.TypesInfo.ObjectOf(v.Sel)
			if o != nil && o.Pkg() != nil && o.Pkg().Path() == "net/http" && o.Name() == "DefaultClient" {
				pass.Reportf(v.Pos(), "http.DefaultClient has no Timeout")
			}
		case *ast.CallExpr:
			id, isID := v.Fun.(*ast.Ident)
			if isID && pass.TypesInfo.ObjectOf(id) == types.Universe.Lookup("new") && len(v.Args) == 1 &&
				isExactNamed(pass.TypesInfo.TypeOf(v.Args[0]), "net/http", "Client") {
				pass.Reportf(v.Pos(), "http.Client created without a Timeout (or Transport.ResponseHeaderTimeout)")
			} else if fn, _ := funcObj(pass, v); isPkg(fn, "net/http", true) &&
				slices.Contains([]string{"Get", "Post", "PostForm", "Head"}, fn.Name()) {
				pass.Reportf(v.Pos(), "http.%s uses http.DefaultClient without a Timeout", fn.Name())
			}
		}
	})
	return nil, nil
}

func isIdentObj(info *types.Info, e ast.Expr, o types.Object) bool {
	if e == nil || o == nil {
		return false
	}
	id, ok := ast.Unparen(e).(*ast.Ident)
	return ok && info.ObjectOf(id) == o
}

func isBoundedHelper(pass *analysis.Pass, fn *types.Func) bool {
	if fn == nil || fn.Pkg() != pass.Pkg || fn.Signature().Params().Len() != 1 {
		return false
	}
	body, param, info := localBody(pass, fn), fn.Signature().Params().At(0), pass.TypesInfo
	if body == nil || len(body.List) == 0 {
		return false
	}
	reassigned := false
	ast.Inspect(body, func(n ast.Node) bool {
		if as, ok := n.(*ast.AssignStmt); ok {
			reassigned = slices.ContainsFunc(as.Lhs, func(l ast.Expr) bool { return isIdentObj(info, l, param) })
		}
		return !reassigned
	})
	if reassigned {
		return false
	}
	// Case A: returns constants or param inside a switch whose case values are all constants.
	constSwitch, allSafe := false, true
	ast.Inspect(body, func(n ast.Node) bool {
		if sw, ok := n.(*ast.SwitchStmt); ok {
			if isIdentObj(info, sw.Tag, param) {
				okCases := true
				for _, s := range sw.Body.List {
					cc := s.(*ast.CaseClause)
					okCases = okCases && !slices.ContainsFunc(cc.List, func(e ast.Expr) bool {
						return info.Types[e].Value == nil
					})
					for _, st := range cc.Body {
						if ret, ok := st.(*ast.ReturnStmt); ok {
							allSafe = allSafe && !slices.ContainsFunc(ret.Results, func(res ast.Expr) bool {
								return info.Types[res].Value == nil && !(len(cc.List) > 0 && isIdentObj(info, res, param))
							})
						}
					}
				}
				constSwitch = okCases
			}
			return false
		}
		if ret, ok := n.(*ast.ReturnStmt); ok {
			allSafe = allSafe && !slices.ContainsFunc(ret.Results, func(res ast.Expr) bool {
				return info.Types[res].Value == nil && !isRoutePatternCall(pass, res)
			})
		}
		return true
	})
	if constSwitch && allSafe {
		return true
	}
	// Case B: integer range guard `if p < c1 || p > c2 { return const }` + strconv.Itoa(p).
	if len(body.List) == 2 {
		ifS, ok1 := body.List[0].(*ast.IfStmt)
		ret, ok2 := body.List[1].(*ast.ReturnStmt)
		if ok1 && ok2 && ifS.Else == nil && len(ret.Results) == 1 && isBoundedIntGuard(pass, ifS.Cond, param) &&
			isBlockTerminator(pass, ifS.Body.List) {
			if rc, ok := ast.Unparen(ret.Results[0]).(*ast.CallExpr); ok && len(rc.Args) == 1 &&
				isIdentObj(info, rc.Args[0], param) {
				cf, _ := funcObj(pass, rc)
				return isPkg(cf, "strconv", true) && cf.Name() == "Itoa"
			}
		}
	}
	// Case C: bounded-map cardinality cap (len(M) >= cap, no delete/clear/mutation, insert before return).
	return isBoundedMapHelper(pass, body, fn.Signature().Recv(), param)
}

func isBoundedMapHelper(pass *analysis.Pass, body *ast.BlockStmt, recv, param types.Object) bool {
	if !types.Identical(param.Type().Underlying(), types.Typ[types.String]) {
		return false
	}
	info, lenObj := pass.TypesInfo, types.Universe.Lookup("len")
	var target []types.Object
	var capRHS ast.Expr
	capIdx, safe, sawIns := -1, true, false
	for i, s := range body.List {
		ifS, ok := s.(*ast.IfStmt)
		if ok && ifS.Init == nil && ifS.Else == nil && isBlockTerminator(pass, ifS.Body.List) {
			if b, ok := ast.Unparen(ifS.Cond).(*ast.BinaryExpr); ok {
				l, r := b.X, b.Y
				if b.Op == token.LEQ || b.Op == token.LSS {
					l, r = r, l
				} else if b.Op != token.GEQ && b.Op != token.GTR {
					continue
				}
				if c, ok := ast.Unparen(l).(*ast.CallExpr); ok && len(c.Args) == 1 && isIdentObj(info, c.Fun, lenObj) {
					p, t := objChain(pass, c.Args[0]), info.TypeOf(c.Args[0])
					if len(p) > 0 && t != nil && (p[0] == recv || p[0].Parent() == pass.Pkg.Scope()) {
						if _, isM := t.Underlying().(*types.Map); isM {
							target, capRHS, capIdx = p, r, i
							break
						}
					}
				}
			}
		}
	}
	if target == nil {
		return false
	}
	same := func(e ast.Expr) bool { return slices.Equal(objChain(pass, e), target) }
	pfx := func(e ast.Expr) bool {
		p := objChain(pass, e)
		return len(p) > 0 && len(p) <= len(target) && slices.Equal(p, target[:len(p)])
	}
	isKey := func(e ast.Expr) bool {
		ix, ok := ast.Unparen(e).(*ast.IndexExpr)
		return ok && same(ix.X) && isIdentObj(info, ix.Index, param)
	}
	ast.Inspect(capRHS, func(n ast.Node) bool {
		e, ok := n.(ast.Expr)
		safe = safe && !(ok && same(e))
		return safe
	})
	ast.Inspect(body, func(n ast.Node) bool {
		switch v := n.(type) {
		case *ast.FuncLit, *ast.LabeledStmt:
			safe = false
		case *ast.BranchStmt:
			safe = safe && v.Tok != token.GOTO
		case *ast.UnaryExpr:
			safe = safe && (v.Op != token.AND || (!isIdentObj(info, v.X, param) && !pfx(v.X)))
		case *ast.CallExpr:
			safe = safe && !isIdentObj(info, v.Fun, types.Universe.Lookup("delete")) &&
				!isIdentObj(info, v.Fun, types.Universe.Lookup("clear")) &&
				(isIdentObj(info, v.Fun, lenObj) || !slices.ContainsFunc(v.Args, same))
		case *ast.AssignStmt:
			for _, lhs := range v.Lhs {
				if ix, ok := ast.Unparen(lhs).(*ast.IndexExpr); ok && same(ix.X) {
					safe = safe && slices.Index(body.List, ast.Stmt(v)) > capIdx && v.Tok == token.ASSIGN &&
						len(v.Lhs) == 1 && isIdentObj(info, ix.Index, param)
				} else if pfx(lhs) {
					safe = false
				}
			}
		case *ast.RangeStmt:
			safe = safe && !isIdentObj(info, v.Key, param) && !isIdentObj(info, v.Value, param) &&
				(v.Key == nil || !pfx(v.Key)) && (v.Value == nil || !pfx(v.Value))
		}
		return safe
	})
	for i := 0; safe && i < len(body.List); i++ {
		s := body.List[i]
		if as, ok := s.(*ast.AssignStmt); ok && i > capIdx && len(as.Lhs) == 1 && isKey(as.Lhs[0]) {
			sawIns = true
			continue
		}
		okP := false
		if ifS, ok := s.(*ast.IfStmt); ok && ifS.Else == nil {
			if as, ok := ifS.Init.(*ast.AssignStmt); ok && len(as.Lhs) == 2 && len(as.Rhs) == 1 && isKey(as.Rhs[0]) {
				if id, ok := ast.Unparen(as.Lhs[1]).(*ast.Ident); ok && id.Name != "_" {
					okP = isIdentObj(info, ifS.Cond, info.ObjectOf(id))
				}
			}
		} else if _, isRet := s.(*ast.ReturnStmt); isRet {
			okP = sawIns
		}
		ast.Inspect(s, func(n ast.Node) bool {
			if r, isR := n.(*ast.ReturnStmt); isR {
				safe = len(r.Results) > 0 && !slices.ContainsFunc(r.Results, func(e ast.Expr) bool {
					return info.Types[e].Value == nil && (!okP || !isIdentObj(info, e, param))
				})
			}
			return safe
		})
	}
	return safe && sawIns
}

func isBoundedIntGuard(pass *analysis.Pass, cond ast.Expr, p types.Object) bool {
	bin, ok := ast.Unparen(cond).(*ast.BinaryExpr)
	if !ok || bin.Op != token.LOR {
		return false
	}
	cmpBound := func(e ast.Expr, op token.Token) (int64, bool) {
		b, ok := ast.Unparen(e).(*ast.BinaryExpr)
		if !ok || b.Op != op || !isIdentObj(pass.TypesInfo, b.X, p) {
			return 0, false
		}
		if tv := pass.TypesInfo.Types[b.Y]; tv.Value != nil && tv.Value.Kind() == constant.Int {
			return constant.Int64Val(tv.Value)
		}
		return 0, false
	}
	lo, ok1 := cmpBound(bin.X, token.LSS)
	hi, ok2 := cmpBound(bin.Y, token.GTR)
	if !ok1 || !ok2 {
		lo, ok1 = cmpBound(bin.Y, token.LSS)
		hi, ok2 = cmpBound(bin.X, token.GTR)
	}
	return ok1 && ok2 && hi >= lo && hi-lo <= 10000
}

func isRoutePatternCall(pass *analysis.Pass, e ast.Expr) bool {
	if c, ok := ast.Unparen(e).(*ast.CallExpr); ok {
		fn, _ := funcObj(pass, c)
		return isPkg(fn, httpxPkg, true) && fn.Name() == "RoutePattern"
	}
	return false
}

func isBoundedLocalVar(pass *analysis.Pass, scope ast.Node, obj *types.Var, seen map[*types.Var]bool) bool {
	if scope == nil || obj == nil || obj.IsField() || obj.Parent() == pass.Pkg.Scope() || seen[obj] {
		return false
	}
	seen[obj] = true
	info, assigned, ok := pass.TypesInfo, false, true
	isBounded := func(e ast.Expr) bool {
		e = ast.Unparen(e)
		if info.Types[e].Value != nil || isRoutePatternCall(pass, e) {
			return true
		}
		if c, isCall := e.(*ast.CallExpr); isCall {
			if fn, _ := funcObj(pass, c); isBoundedHelper(pass, fn) {
				return true
			}
		}
		if id, isID := e.(*ast.Ident); isID {
			if v, isVar := info.ObjectOf(id).(*types.Var); isVar {
				return isBoundedLocalVar(pass, scope, v, seen)
			}
		}
		return false
	}
	ast.Inspect(scope, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.UnaryExpr:
			ok = ok && (s.Op != token.AND || !isIdentObj(info, s.X, obj))
		case *ast.ValueSpec:
			for i, nm := range s.Names {
				if info.Defs[nm] == obj {
					assigned, ok = true, ok && (i >= len(s.Values) || isBounded(s.Values[i]))
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range s.Lhs {
				if isIdentObj(info, lhs, obj) {
					assigned = true
					ok = ok && (s.Tok == token.DEFINE || s.Tok == token.ASSIGN) && i < len(s.Rhs) && isBounded(s.Rhs[i])
				}
			}
		case *ast.RangeStmt:
			if isIdentObj(info, s.Key, obj) || isIdentObj(info, s.Value, obj) {
				assigned, ok = true, false
			}
		case *ast.IncDecStmt:
			ok = ok && !isIdentObj(info, s.X, obj)
		}
		return ok
	})
	return assigned && ok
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
		if isRoutePatternCall(pass, v) {
			return false
		}
		cf, sel := funcObj(pass, v)
		if isPkg(cf, "net/http", false) && (cf.Name() == "PathValue" ||
			(cf.Name() == "Get" && sel != nil && isNamed(pass.TypesInfo.TypeOf(sel.X), "net/http", "Header"))) {
			return true
		}
		if isPkg(cf, "strconv", true) &&
			slices.Contains([]string{"Itoa", "FormatInt", "FormatUint", "FormatFloat"}, cf.Name()) {
			return len(v.Args) > 0 && isHighCardinalityIn(pass, scope, v.Args[0])
		}
		if isPkg(cf, "fmt", true) && cf.Name() == "Sprintf" {
			return len(v.Args) > 1 && slices.ContainsFunc(v.Args[1:], func(a ast.Expr) bool {
				return isHighCardinalityIn(pass, scope, a)
			})
		}
	case *ast.SelectorExpr:
		u, isURL := v.X.(*ast.SelectorExpr)
		reqField := v.Sel.Name == "RequestURI" || v.Sel.Name == "Method" ||
			v.Sel.Name == "RemoteAddr" || v.Sel.Name == "Host"
		if (v.Sel.Name == "Path" && isURL && u.Sel.Name == "URL" && isNamed(pass.TypesInfo.TypeOf(u), "net/url", "URL")) ||
			(reqField && isNamed(pass.TypesInfo.TypeOf(v.X), "net/http", "Request")) {
			return true
		}
		if id, ok := v.X.(*ast.Ident); ok {
			ln := strings.ToLower(id.Name)
			if ln == "req" || ln == "request" || strings.HasSuffix(ln, "req") {
				return true
			}
		}
	case *ast.Ident:
		vobj, isVar := pass.TypesInfo.ObjectOf(v).(*types.Var)
		return isVar && !isBoundedLocalVar(pass, scope, vobj, map[*types.Var]bool{})
	}
	return false
}

func runGGO007(pass *analysis.Pass) (any, error) {
	methods := []string{
		"With", "WithLabelValues", "GetMetricWithLabelValues", "MustCurryWith", "CurryWith", "GetMetricWith",
	}
	visitProd(pass, "GGO007", []ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node, _ allowSet) {
		c := n.(*ast.CallExpr)
		fn, _ := funcObj(pass, c)
		if fn == nil || fn.Pkg() == nil || !slices.Contains(methods, fn.Name()) {
			return
		}
		pp := fn.Pkg().Path()
		if !strings.HasSuffix(pp, "client_golang/prometheus") && !strings.Contains(pp, "contrib/obs/prom") {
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
	prefs := []string{"New", "Open", "Build"}
	visitProd(pass, "GGO008", []ast.Node{(*ast.FuncDecl)(nil)}, func(n ast.Node, _ allowSet) {
		fd := n.(*ast.FuncDecl)
		if fd.Recv != nil || !ast.IsExported(fd.Name.Name) || !slices.ContainsFunc(prefs, func(pref string) bool {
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
				osig, isFn := types.Unalias(sl.Elem()).Underlying().(*types.Signature)
				if isFn && osig.Results().Len() == 1 && types.Identical(osig.Results().At(0).Type(), errorType) &&
					(p.Len() == 1 || isNamed(p.At(0).Type(), "context", "Context")) {
					return
				}
			}
		}
		pass.Reportf(fd.Pos(), "constructor %s returns error without functional options", fd.Name.Name)
	})
	return nil, nil
}

func runGGO009(pass *analysis.Pass) (any, error) {
	split := func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }
	hotPkgs := strings.FieldsFunc(flagOr(pass, "hot-packages", corePkg), split)
	if !slices.ContainsFunc(hotPkgs, func(p string) bool {
		return pass.Pkg.Path() == p || strings.HasPrefix(pass.Pkg.Path(), p+"/")
	}) {
		return nil, nil
	}
	unsafeAPIs := []string{"Pointer", "Slice", "Add", "String", "SliceData", "StringData"}
	reflAPIs := []string{"TypeOf", "TypeFor", "NumField", "Field", "FieldByName", "MethodByName", "Implements"}
	hotNames := []string{
		"ServeHTTP", "serve", "dispatch", "dispatchTemplate", "bind", "validate",
		"validateWithContext", "decodeJSON", "writeSuccess", "writeError", "writeJSONOK",
		"writeHealth", "handleReadyz", "Handler",
	}
	reported := map[token.Pos]bool{}
	nodes := []ast.Node{(*ast.SelectorExpr)(nil), (*ast.FuncLit)(nil), (*ast.FuncDecl)(nil)}
	visitProd(pass, "GGO009", nodes, func(n ast.Node, al allowSet) {
		switch v := n.(type) {
		case *ast.SelectorExpr:
			o := pass.TypesInfo.ObjectOf(v.Sel)
			if o != nil && o.Pkg() != nil && o.Pkg().Path() == "unsafe" && slices.Contains(unsafeAPIs, o.Name()) {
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
						t := sig.Params().At(i).Type()
						hot = isNamed(t, "net/http", "Request") || isNamed(t, "net/http", "ResponseWriter")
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
				fn, sel := funcObj(pass, c)
				if !isPkg(fn, "reflect", false) {
					return true
				}
				isTag := sel != nil && (fn.Name() == "Get" || fn.Name() == "Lookup") &&
					isNamed(pass.TypesInfo.TypeOf(sel.X), "reflect", "StructTag")
				if slices.Contains(reflAPIs, fn.Name()) || isTag {
					reported[c.Pos()] = true
					pass.Reportf(c.Pos(), "reflection API used on request hot path; compile binding/validation plans at startup")
				}
				return true
			})
		}
	})
	return nil, nil
}
