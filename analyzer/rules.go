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
	"path/filepath"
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

var ruleFixes = [...]struct{ id, msg string }{
	{"GGO001", "Import only <module>/contract (or subpackages) or allowed_shared; keep domain/app free of contrib/."},
	{"GGO002", "Single Handling Rule: wrap (%w) or log once, never both in one branch."},
	{"GGO003", "Remove func init(), var _ call initializers, and package-level stateful deps/maps."},
	{"GGO004", "Add explicit Public(), RequireAuth(), or non-empty RequirePerm(\"<domain:action>\")."},
	{"GGO005", "Propagate ctx (or context.WithoutCancel(ctx), or // ggo:allow GGO005 <reason>)."},
	{"GGO006", "Set a non-zero Timeout on http.Client (or Transport.ResponseHeaderTimeout)."},
	{"GGO007", "Use bounded label values (constants/route templates), not dynamic vars or URL paths."},
	{"GGO008", "Use functional options returning error: NewX(opts ...Option) (*T, error)."},
	{"GGO009", "Avoid unsafe APIs in core subpackages and uncached type/tag reflection on hot paths."},
	{"GGO010", "Declare explicit auth policy for every gRPC, Connect, or MQ handler."},
	{"GGO011", "Move outbound HTTP/gRPC/Connect calls outside WithinTx; use kit/outbox inside the transaction."},
	{"GGO012", "Replace DB write + spi.Publisher.Publish dual-write with kit/outbox.Store.Enqueue inside WithinTx."},
	{"GGO013", "Use WaitGroup.Go/errgroup.Group.Go with recover() and avoid capturing http.ResponseWriter/*http.Request."},
	{"GGO014", "Use bounded low-cardinality attributes (constants, enums, httpx.RoutePattern) on OTel Meter calls."},
}

func ruleFixFor(r string) string {
	if i := slices.IndexFunc(ruleFixes[:], func(f struct{ id, msg string }) bool { return f.id == r }); i >= 0 {
		return ruleFixes[i].msg
	}
	return ""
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
	if v := pass.Analyzer; v != nil {
		if f := v.Flags.Lookup(name); f != nil {
			return f.Value.String()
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
	for _, f := range pass.Files {
		set := allowSet{sameLine: map[int]bool{}, standalone: map[int]bool{}}
		var lines [][]byte
		loaded := false
		for _, cg := range f.Comments {
			for _, c := range cg.List {
				sub := allowRe.FindStringSubmatch(c.Text)
				if len(sub) != 3 || sub[1] != rule {
					continue
				}
				pos := pass.Fset.Position(c.Pos())
				set.sameLine[pos.Line] = true
				if !loaded {
					loaded = true
					if tf := pass.Fset.File(f.Pos()); tf != nil {
						if data, err := os.ReadFile(tf.Name()); err == nil {
							lines = bytes.Split(data, []byte("\n"))
						}
					}
				}
				if pos.Line >= 1 && pos.Line <= len(lines) && pos.Column >= 1 &&
					pos.Column-1 <= len(lines[pos.Line-1]) && len(bytes.TrimSpace(lines[pos.Line-1][:pos.Column-1])) == 0 {
					set.standalone[pos.Line] = true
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
	if i := slices.IndexFunc(pass.Files, func(f *ast.File) bool { return pos >= f.Pos() && pos <= f.End() }); i >= 0 {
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
	fd := enclosingFuncDecl(pass, pos)
	if fd == nil {
		return ""
	}
	if fd.Recv != nil && len(fd.Recv.List) > 0 {
		return types.TypeString(pass.TypesInfo.TypeOf(fd.Recv.List[0].Type), nil) + "." + fd.Name.Name
	}
	return fd.Name.Name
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
				for _, lhs := range s.Lhs {
					if ix, ok := ast.Unparen(lhs).(*ast.IndexExpr); ok && isIdentObj(pass.TypesInfo, ix.X, obj) {
						overwrites += 2
					}
				}
				if (s.Tok != token.DEFINE && s.Tok != token.ASSIGN) || len(s.Lhs) != len(s.Rhs) {
					return true
				}
				for i, lhs := range s.Lhs {
					if id, ok := ast.Unparen(lhs).(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == obj {
						checkVal(s.Rhs[i])
					}
				}
			case *ast.CallExpr:
				if isIdentObj(pass.TypesInfo, s.Fun, types.Universe.Lookup("clear")) &&
					len(s.Args) == 1 && isIdentObj(pass.TypesInfo, s.Args[0], obj) {
					overwrites += 2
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
	return isExactNamed(t, pkg, name)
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
	track := func(lhs, rhs ast.Expr) bool {
		id, ok := ast.Unparen(lhs).(*ast.Ident)
		if !ok {
			return true
		}
		o := pass.TypesInfo.ObjectOf(id)
		if o == errObj {
			return false
		}
		if o != nil {
			if isErrWrapExpr(pass, rhs, wrapped) {
				wrapped[o] = true
			} else {
				delete(wrapped, o)
			}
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
		case *ast.SwitchStmt, *ast.TypeSwitchStmt:
			var body *ast.BlockStmt
			if sw, ok := v.(*ast.SwitchStmt); ok {
				body = sw.Body
			} else {
				body = v.(*ast.TypeSwitchStmt).Body
			}
			for _, cs := range body.List {
				scanBlock(cs.(*ast.CaseClause).Body)
			}
		case *ast.SelectStmt:
			for _, cs := range v.Body.List {
				scanBlock(cs.(*ast.CommClause).Body)
			}
		case *ast.ReturnStmt:
			returned = returned || (len(v.Results) == 0 && named[errObj])
			returned = returned || slices.ContainsFunc(v.Results, func(res ast.Expr) bool {
				return isErrWrapExpr(pass, res, wrapped)
			})
		default:
			if as, ok := s.(*ast.AssignStmt); ok && len(as.Lhs) == len(as.Rhs) {
				for i := range as.Lhs {
					if !track(as.Lhs[i], as.Rhs[i]) {
						return logged, returned, bad || (logged && returned)
					}
				}
			} else if ds, ok := s.(*ast.DeclStmt); ok {
				for _, sp := range ds.Decl.(*ast.GenDecl).Specs {
					vs, ok := sp.(*ast.ValueSpec)
					for i, nm := range vs.Names {
						if ok && i < len(vs.Values) && !track(nm, vs.Values[i]) {
							return logged, returned, bad || (logged && returned)
						}
					}
				}
			}
			ast.Inspect(s, func(cur ast.Node) bool {
				if _, ok := cur.(*ast.FuncLit); ok {
					return false
				}
				if c, ok := cur.(*ast.CallExpr); ok {
					fn, _ := funcObj(pass, c)
					logged = logged || (isSlogErrCall(pass, c, fn) && mentionsAnyObj(pass, c, wrapped))
				}
				return true
			})
		}
	}
	return logged, returned, bad || (logged && returned)
}

func isForbiddenGlobal(pp, tn string) bool {
	return slices.ContainsFunc(forbiddenGlobals, func(g struct {
		match string
		mode  uint8
		names []string
	}) bool {
		return slices.Contains(g.names, tn) && ((g.mode == 0 && pp == g.match) ||
			(g.mode == 1 && strings.HasSuffix(pp, g.match)) || (g.mode == 2 && strings.Contains(pp, g.match)))
	})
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
		hasAuth, emptyPerm, seen := false, false, map[*types.Var]bool{}
		var scanArg func(ast.Expr)
		scanArg = func(e ast.Expr) {
			e = ast.Unparen(e)
			if ac, ok := isAppendCall(pass, e); ok {
				for _, el := range ac.Args {
					scanArg(el)
				}
			} else if oc, ok := e.(*ast.CallExpr); ok {
				if ofn, _ := funcObj(pass, oc); isPkg(ofn, httpxPkg, false) {
					if ofn.Name() == "Public" || ofn.Name() == "RequireAuth" {
						hasAuth = true
					} else if ofn.Name() == "RequirePerm" {
						hasC := slices.ContainsFunc(oc.Args, func(a ast.Expr) bool {
							return strings.TrimSpace(textConst(pass, a)) != ""
						})
						bad := !hasC || slices.ContainsFunc(oc.Args, func(a ast.Expr) bool {
							return isBlankConst(pass, a)
						})
						hasAuth, emptyPerm = hasAuth || !bad, emptyPerm || bad
					}
				}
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
			pass.Reportf(c.Pos(), "endpoint %s %s has empty RequirePerm() (needs non-blank string constant)", verb, pat)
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
		return !ok || tv.Value == nil || (tv.Value.Kind() != constant.Int && tv.Value.Kind() != constant.Float) ||
			constant.Sign(tv.Value) > 0
	}
	const noTimeout = "http.Client created without a Timeout (or Transport.ResponseHeaderTimeout)"
	nodes := []ast.Node{
		(*ast.CompositeLit)(nil), (*ast.ValueSpec)(nil), (*ast.SelectorExpr)(nil), (*ast.CallExpr)(nil),
	}
	visitProd(pass, "GGO006", nodes, func(n ast.Node, _ allowSet) {
		switch v := n.(type) {
		case *ast.CompositeLit:
			if !isNamed(pass.TypesInfo.TypeOf(v.Type), "net/http", "Client") {
				return
			}
			if !slices.ContainsFunc(v.Elts, func(el ast.Expr) bool {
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
			}) {
				pass.Reportf(v.Pos(), noTimeout)
			}
		case *ast.ValueSpec:
			if len(v.Values) == 0 && v.Type != nil && isExactNamed(pass.TypesInfo.TypeOf(v.Type), "net/http", "Client") {
				pass.Reportf(v.Pos(), noTimeout)
			}
		case *ast.SelectorExpr:
			if o := pass.TypesInfo.ObjectOf(v.Sel); o != nil && o.Pkg() != nil &&
				o.Pkg().Path() == "net/http" && o.Name() == "DefaultClient" {
				pass.Reportf(v.Pos(), "http.DefaultClient has no Timeout")
			}
		case *ast.CallExpr:
			if id, ok := v.Fun.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == types.Universe.Lookup("new") &&
				len(v.Args) == 1 && isExactNamed(pass.TypesInfo.TypeOf(v.Args[0]), "net/http", "Client") {
				pass.Reportf(v.Pos(), noTimeout)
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
	reassigned, constSwitch, allSafe := false, false, true
	ast.Inspect(body, func(n ast.Node) bool {
		if as, ok := n.(*ast.AssignStmt); ok {
			reassigned = slices.ContainsFunc(as.Lhs, func(l ast.Expr) bool { return isIdentObj(info, l, param) })
		}
		if _, isLit := n.(*ast.FuncLit); isLit {
			allSafe = false
		}
		return !reassigned && allSafe
	})
	if reassigned || !allSafe {
		return false
	}
	// Case A: returns constants or param inside a switch whose case values are all constants.
	ast.Inspect(body, func(n ast.Node) bool {
		if sw, ok := n.(*ast.SwitchStmt); ok {
			if isIdentObj(info, sw.Tag, param) && sw.Body != nil {
				constSwitch = true
				for _, s := range sw.Body.List {
					cc := s.(*ast.CaseClause)
					constSwitch = constSwitch && !slices.ContainsFunc(cc.List, func(e ast.Expr) bool {
						return info.Types[e].Value == nil
					})
					ast.Inspect(cc, func(cn ast.Node) bool {
						if ret, ok := cn.(*ast.ReturnStmt); ok {
							allSafe = allSafe && !slices.ContainsFunc(ret.Results, func(res ast.Expr) bool {
								return info.Types[res].Value == nil && !(len(cc.List) > 0 && isIdentObj(info, res, param))
							})
						}
						return allSafe
					})
				}
				return false
			}
			return allSafe
		}
		if ret, ok := n.(*ast.ReturnStmt); ok {
			allSafe = allSafe && !slices.ContainsFunc(ret.Results, func(res ast.Expr) bool {
				return info.Types[res].Value == nil && !isRoutePatternCall(pass, res)
			})
		}
		return allSafe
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
	return false
}

func isConstStringTable(pass *analysis.Pass, e ast.Expr, seen map[*types.Var]bool) bool {
	if cl, ok := ast.Unparen(e).(*ast.CompositeLit); ok && len(cl.Elts) > 0 {
		return !slices.ContainsFunc(cl.Elts, func(el ast.Expr) bool {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				el = kv.Value
			}
			tv := pass.TypesInfo.Types[el]
			return tv.Value == nil || tv.Value.Kind() != constant.String
		})
	}
	if id, ok := ast.Unparen(e).(*ast.Ident); ok {
		if v, ok := pass.TypesInfo.ObjectOf(id).(*types.Var); ok && !seen[v] {
			seen[v] = true
			rhs, ow := resolveVarExprs(pass, v)
			return ow == 1 && len(rhs) == 1 && isConstStringTable(pass, rhs[0], seen)
		}
	}
	return false
}

func isBoundedIntGuard(pass *analysis.Pass, cond ast.Expr, p types.Object) bool {
	bin, ok := ast.Unparen(cond).(*ast.BinaryExpr)
	if !ok || bin.Op != token.LOR {
		return false
	}
	bound := func(e ast.Expr, op token.Token) (int64, bool) {
		b, ok := ast.Unparen(e).(*ast.BinaryExpr)
		if !ok || b.Op != op || !isIdentObj(pass.TypesInfo, b.X, p) {
			return 0, false
		}
		tv := pass.TypesInfo.Types[b.Y]
		if tv.Value == nil || tv.Value.Kind() != constant.Int {
			return 0, false
		}
		return constant.Int64Val(tv.Value)
	}
	lo, ok1 := bound(bin.X, token.LSS)
	hi, ok2 := bound(bin.Y, token.GTR)
	if !ok1 || !ok2 {
		lo, ok1 = bound(bin.Y, token.LSS)
		hi, ok2 = bound(bin.X, token.GTR)
	}
	return ok1 && ok2 && hi >= lo && hi-lo <= 10000
}

func isRoutePatternCall(pass *analysis.Pass, e ast.Expr) bool {
	c, ok := ast.Unparen(e).(*ast.CallExpr)
	if !ok {
		return false
	}
	fn, _ := funcObj(pass, c)
	return isPkg(fn, httpxPkg, true) && fn.Name() == "RoutePattern"
}

func isBoundedLocalVar(pass *analysis.Pass, scope ast.Node, obj *types.Var, seen map[*types.Var]bool) bool {
	if scope == nil || obj == nil || obj.IsField() || obj.Parent() == pass.Pkg.Scope() || seen[obj] {
		return false
	}
	seen[obj] = true
	info, assigned, ok := pass.TypesInfo, false, true
	isBounded := func(e ast.Expr) bool {
		if e = ast.Unparen(e); info.Types[e].Value != nil || isRoutePatternCall(pass, e) {
			return true
		}
		if c, ok := e.(*ast.CallExpr); ok {
			fn, _ := funcObj(pass, c)
			return isBoundedHelper(pass, fn)
		}
		if id, ok := e.(*ast.Ident); ok {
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
	case *ast.IndexExpr:
		return !isConstStringTable(pass, v.X, map[*types.Var]bool{})
	case *ast.CallExpr:
		if isRoutePatternCall(pass, v) {
			return false
		}
		cf, _ := funcObj(pass, v)
		if isBoundedHelper(pass, cf) {
			return false
		}
		if isPkg(cf, "strconv", true) &&
			slices.Contains([]string{"Itoa", "FormatInt", "FormatUint", "FormatFloat"}, cf.Name()) {
			return len(v.Args) > 0 && isHighCardinalityIn(pass, scope, v.Args[0])
		}
		if isPkg(cf, "fmt", true) && cf.Name() == "Sprintf" {
			return slices.ContainsFunc(v.Args, func(a ast.Expr) bool { return isHighCardinalityIn(pass, scope, a) })
		}
		return true
	case *ast.SelectorExpr:
		return true
	case *ast.Ident:
		vobj, isVar := pass.TypesInfo.ObjectOf(v).(*types.Var)
		return isVar && !isBoundedLocalVar(pass, scope, vobj, map[*types.Var]bool{})
	}
	return false
}

var promMethods = []string{
	"With", "WithLabelValues", "GetMetricWithLabelValues", "MustCurryWith", "CurryWith", "GetMetricWith",
}

func runGGO007(pass *analysis.Pass) (any, error) {
	visitProd(pass, "GGO007", []ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node, _ allowSet) {
		c := n.(*ast.CallExpr)
		fn, _ := funcObj(pass, c)
		if fn == nil || fn.Pkg() == nil || !slices.Contains(promMethods, fn.Name()) {
			return
		}
		pp := fn.Pkg().Path()
		if !strings.HasSuffix(pp, "client_golang/prometheus") && !strings.Contains(pp, "contrib/obs/prom") {
			return
		}
		for _, a := range c.Args {
			els := []ast.Expr{a}
			if cl, ok := a.(*ast.CompositeLit); ok {
				els = cl.Elts
			}
			for _, el := range els {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					el = kv.Value
				}
				if isHighCardinalityExpr(pass, el) {
					if call, ok := el.(*ast.CallExpr); ok {
						el = call.Fun
					}
					pass.Reportf(el.Pos(), "high-cardinality metric label (%s)", exprText(el))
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
				if isFn && osig.Params().Len() == 1 && osig.Results().Len() == 1 &&
					types.Identical(osig.Results().At(0).Type(), errorType) &&
					(p.Len() == 1 || isNamed(p.At(0).Type(), "context", "Context")) {
					return
				}
			}
		}
		pass.Reportf(fd.Pos(), "constructor %s returns error without functional options", fd.Name.Name)
	})
	return nil, nil
}

func isHotSig(sig *types.Signature) bool {
	for i := 0; sig != nil && i < sig.Params().Len(); i++ {
		if t := sig.Params().At(i).Type(); isNamed(t, "net/http", "Request") || isNamed(t, "net/http", "ResponseWriter") {
			return true
		}
	}
	return false
}

func isUnsafeAllowableFile(pass *analysis.Pass, f *ast.File, hotPkgs []string) bool {
	tf := pass.Fset.File(f.Pos())
	if tf == nil {
		return false
	}
	return filepath.Base(tf.Name()) == "bind.go" &&
		slices.ContainsFunc(hotPkgs, func(p string) bool { return pass.Pkg.Path() == p+"/httpx" })
}

func runGGO009(pass *analysis.Pass) (any, error) {
	hotPkgs := strings.FieldsFunc(flagOr(pass, "hot-packages", corePkg), func(r rune) bool {
		return r == ',' || r == ' ' || r == '\t'
	})
	if !slices.ContainsFunc(hotPkgs, func(p string) bool {
		return pass.Pkg.Path() == p || strings.HasPrefix(pass.Pkg.Path(), p+"/")
	}) {
		return nil, nil
	}
	unsafeAPIs := []string{"Pointer", "Slice", "Add", "String", "SliceData", "StringData"}
	reflAPIs := []string{
		"TypeOf", "TypeFor", "ValueOf", "DeepEqual", "NumField", "Field", "FieldByName", "MethodByName", "Implements",
	}
	hotNames := []string{
		"ServeHTTP", "Bind", "Validate", "serve", "dispatch", "dispatchTemplate", "bind", "validate",
		"validateWithContext", "decodeJSON", "writeSuccess", "writeError", "writeJSONOK",
		"writeHealth", "handleReadyz", "Handler",
	}
	alIdx, reported := allowIndex(pass, "GGO009"), map[token.Pos]bool{}
	var scan func(ast.Node, bool)
	scan = func(root ast.Node, follow bool) {
		var helpers []*ast.BlockStmt
		ast.Inspect(root, func(cur ast.Node) bool {
			if cl, ok := cur.(*ast.CompositeLit); ok && isNamed(pass.TypesInfo.TypeOf(cl), "sync", "Pool") {
				for _, el := range cl.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); !ok || exprText(kv.Key) != "New" {
						scan(el, follow)
					}
				}
				return false
			}
			c, ok := cur.(*ast.CallExpr)
			if !ok {
				return true
			}
			fn, sel := funcObj(pass, c)
			if fn != nil && follow {
				if hb := localBody(pass, fn); hb != nil {
					helpers = append(helpers, hb)
				}
			}
			f := fileOf(pass, c.Pos())
			if f == nil || isTestFile(pass, f) || reported[c.Pos()] || isAllowed(pass, alIdx[f], c) ||
				!isPkg(fn, "reflect", false) {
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
		for _, hb := range helpers {
			scan(hb, false)
		}
	}
	nodes := []ast.Node{(*ast.ImportSpec)(nil), (*ast.SelectorExpr)(nil), (*ast.FuncDecl)(nil), (*ast.FuncLit)(nil)}
	insp := pass.ResultOf[inspect.Analyzer].(*inspector.Inspector)
	insp.Preorder(nodes, func(n ast.Node) {
		f := fileOf(pass, n.Pos())
		if f == nil || isTestFile(pass, f) {
			return
		}
		al := alIdx[f]
		canExemptUnsafe := isUnsafeAllowableFile(pass, f, hotPkgs) && isAllowed(pass, al, n)
		switch v := n.(type) {
		case *ast.ImportSpec:
			if strings.Trim(v.Path.Value, `"`) == "unsafe" && !canExemptUnsafe {
				pass.Reportf(v.Pos(), "unsafe import is not allowed in core packages")
			}
		case *ast.SelectorExpr:
			o := pass.TypesInfo.ObjectOf(v.Sel)
			if o != nil && o.Pkg() != nil && !canExemptUnsafe {
				if o.Pkg().Path() == "unsafe" && slices.Contains(unsafeAPIs, o.Name()) {
					pass.Reportf(v.Pos(), "unsafe API is not allowed in core packages (unsafe.%s)", o.Name())
				} else if o.Pkg().Path() == "reflect" && (o.Name() == "UnsafePointer" || o.Name() == "UnsafeAddr") {
					pass.Reportf(v.Pos(), "unsafe reflection method is not allowed in core packages (reflect.%s)", o.Name())
				}
			}
		case *ast.FuncDecl:
			if isAllowed(pass, al, v) {
				return
			}
			var sig *types.Signature
			if obj, ok := pass.TypesInfo.Defs[v.Name].(*types.Func); ok {
				sig, _ = obj.Type().(*types.Signature)
			}
			if r := slices.ContainsFunc([]string{"compile", "make", "walk", "New"}, func(p string) bool {
				return strings.HasPrefix(v.Name.Name, p)
			}); v.Body != nil && (isHotSig(sig) || (!r && slices.Contains(hotNames, v.Name.Name))) {
				scan(v.Body, true)
			}
		case *ast.FuncLit:
			if isAllowed(pass, al, v) {
				return
			}
			if sig, ok := pass.TypesInfo.TypeOf(v).(*types.Signature); ok && isHotSig(sig) {
				scan(v.Body, true)
			}
		}
	})
	return nil, nil
}
