package analyzer

import (
	"flag"
	"go/ast"
	"go/printer"
	"go/token"
	"go/types"
	"path"
	"regexp"
	"strings"

	"golang.org/x/tools/go/analysis"
)

// corePkg is the import path of the framework kernel. Rules resolve
// framework symbols against this path through type information, so import
// aliases and dot-imports are handled correctly.
const corePkg = "github.com/RunningShrimp/ggo/core"

// ruleFix carries the advisory "报错即 Prompt" suggested_fix per rule. It is
// applied by the run layer; analysistest fixtures only assert messages.
var ruleFix = map[string]string{
	"GGO001": "Route the dependency through internal/modules/<B>/contract (an interface owned by the consumer) or move shared code to an allowed_shared package.",
	"GGO002": "Apply the Single Handling Rule: either wrap and return the error (%w), or log it once at the boundary — never both in the same branch.",
	"GGO003": "Remove func init() and the package-level dependency; construct them in the module constructor and hand them over with functional options.",
	"GGO004": "Add core.RequirePerm(\"<domain:action>\"), core.RequireAuth(), or core.Public() to the endpoint options (or declare //ggo:auth-inherited when the route group already enforces auth).",
	"GGO005": "Propagate the ctx parameter (or use context.WithoutCancel(ctx) for intentionally detached work).",
	"GGO006": "Set an explicit Timeout on the http.Client (e.g. &http.Client{Timeout: 5 * time.Second}).",
	"GGO007": "Use bounded label values (route template, status class); never raw IDs or URL paths.",
	"GGO008": "Convert the constructor to functional options returning error: NewX(opts ...XOption) (*X, error) (an optional leading context.Context is allowed for constructors performing I/O).",
	"GGO009": "Move reflection into startup plan compilation (compileBindPlan/deriveSchema/makeValidators) and call only precompiled closures on the request path; register a sanctioned residual with a // ggo:allow GGO009 line comment.",
}

// shared helpers ----------------------------------------------------------

// unwrapGenericFun returns the underlying selector expression of a call's
// Fun, transparently unwrapping generic instantiation index expressions.
func unwrapGenericFun(fun ast.Expr) *ast.SelectorExpr {
	switch f := fun.(type) {
	case *ast.SelectorExpr:
		return f
	case *ast.IndexExpr:
		if sel, ok := f.X.(*ast.SelectorExpr); ok {
			return sel
		}
	case *ast.IndexListExpr:
		if sel, ok := f.X.(*ast.SelectorExpr); ok {
			return sel
		}
	}
	return nil
}

// coreFuncOf resolves the function object selected by a call whose Fun is a
// selector into the framework core package. Returns nil when the callee is
// not a core.* function.
func coreFuncOf(pass *analysis.Pass, call *ast.CallExpr) *types.Func {
	sel := unwrapGenericFun(call.Fun)
	if sel == nil {
		return nil
	}
	obj, ok := pass.TypesInfo.ObjectOf(sel.Sel).(*types.Func)
	if !ok || obj == nil || obj.Pkg() == nil || obj.Pkg().Path() != corePkg {
		return nil
	}
	return obj
}

// newFlagSet builds the analyzer flag set from string defaults.
func newFlagSet(defaults map[string]string) flag.FlagSet {
	var fs flag.FlagSet
	for k, v := range defaults {
		fs.String(k, v, "")
	}
	return fs
}

func flagOr(pass *analysis.Pass, name, fallback string) string {
	if pass.Analyzer == nil {
		return fallback
	}
	v := pass.Analyzer.Flags.Lookup(name)
	if v == nil {
		return fallback
	}
	return v.Value.String()
}

func splitList(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	parts := strings.Split(s, ",")
	out := parts[:0]
	for _, p := range parts {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// fileIsTest reports whether the file is a Go test file. Rules skip test
// files by default (documented false-positive avoidance strategy).
func fileIsTest(pass *analysis.Pass, f *ast.File) bool {
	tf := pass.Fset.File(f.Pos())
	if tf == nil {
		return false
	}
	return strings.HasSuffix(tf.Name(), "_test.go")
}

// hasDirectiveNear reports whether the directive comment (e.g. //ggo:detach)
// sits on the same line as node or on the line immediately above it.
func hasDirectiveNear(pass *analysis.Pass, node ast.Node, directive string) bool {
	nodeLine := pass.Fset.Position(node.Pos()).Line
	for _, f := range pass.Files {
		if !containsPos(f, node.Pos()) {
			continue
		}
		for _, cg := range f.Comments {
			endLine := pass.Fset.Position(cg.End()).Line
			startLine := pass.Fset.Position(cg.Pos()).Line
			if endLine == nodeLine-1 || (startLine <= nodeLine && endLine >= nodeLine) {
				for _, c := range cg.List {
					if strings.Contains(c.Text, "//"+directive) {
						return true
					}
				}
			}
		}
	}
	return false
}

// enclosingFuncName returns the name of the (single) function declaration
// containing pos — the baseline fingerprint granularity. Empty at package
// level.
func enclosingFuncName(pass *analysis.Pass, pos token.Pos) string {
	for _, f := range pass.Files {
		if !containsPos(f, pos) {
			continue
		}
		for _, decl := range f.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && containsPos(fd, pos) {
				name := fd.Name.Name
				if fd.Recv != nil && len(fd.Recv.List) > 0 {
					if t := pass.TypesInfo.TypeOf(fd.Recv.List[0].Type); t != nil {
						name = types.TypeString(t, nil) + "." + name
					}
				}
				return name
			}
		}
	}
	return ""
}

func containsPos(n ast.Node, pos token.Pos) bool {
	return pos >= n.Pos() && pos <= n.End()
}

// nodeText renders a normalized single-line snippet of node for violation
// context and baseline fingerprints.
func nodeText(pass *analysis.Pass, node ast.Node) string {
	var sb strings.Builder
	if err := printer.Fprint(&sb, pass.Fset, node); err != nil {
		return ""
	}
	text := sb.String()
	text = strings.Join(strings.Fields(text), " ")
	if len(text) > 160 {
		text = text[:157] + "..."
	}
	return text
}

// Configuration paths are relative to the enclosing go.mod. Drivers without
// module metadata and callers supplying a full import path keep their prefix.
func moduleImportPath(pass *analysis.Pass, prefix string) string {
	prefix = path.Clean(prefix)
	if pass.Module == nil || prefix == pass.Module.Path || strings.HasPrefix(prefix, pass.Module.Path+"/") {
		return prefix
	}
	return path.Join(pass.Module.Path, prefix)
}

// moduleOf extracts the module segment (the path element right after
// modulesRoot) from a package or import path. ok is false when the path is
// not inside the modules tree.
func moduleOf(path, modulesRoot string) (module string, rest string, ok bool) {
	rel, ok := strings.CutPrefix(path, modulesRoot+"/")
	if !ok || rel == "" {
		return "", "", false
	}
	mod, sub, _ := strings.Cut(rel, "/")
	return mod, sub, true
}

// GGO001 — module import boundary ----------------------------------------

func (cfg Config) moduleBoundaryRule() *analysis.Analyzer {
	return &analysis.Analyzer{
		Name: "GGO001",
		Doc:  "reports cross-module implementation imports under internal/modules/<A> that bypass the <B>/contract boundary",
		Flags: newFlagSet(map[string]string{
			"modules-root":     cfg.ModulesRoot,
			"public-contracts": strings.Join(cfg.PublicContracts, ","),
			"allowed-shared":   strings.Join(cfg.AllowedShared, ","),
		}),
		Run: runGGO001,
	}
}

func runGGO001(pass *analysis.Pass) (interface{}, error) {
	root := moduleImportPath(pass, flagOr(pass, "modules-root", DefaultConfig().ModulesRoot))
	curMod, _, inModules := moduleOf(pass.Pkg.Path(), root)
	if !inModules {
		return nil, nil
	}
	contracts := splitList(flagOr(pass, "public-contracts", "contract"))
	shared := splitList(flagOr(pass, "allowed-shared", ""))
	for i, prefix := range shared {
		shared[i] = moduleImportPath(pass, prefix)
	}
	for _, f := range pass.Files {
		if fileIsTest(pass, f) {
			continue
		}
		for _, imp := range f.Imports {
			ipath := strings.Trim(imp.Path.Value, `"`)
			other, sub, ok := moduleOf(ipath, root)
			if !ok || other == curMod {
				continue
			}
			if inPackageList(ipath, shared) {
				continue
			}
			if isContractSuffix(sub, contracts) {
				continue
			}
			pass.Reportf(imp.Pos(), "module %s imports implementation package of module %s (%q); only contract subpackages are allowed", curMod, other, ipath)
		}
	}
	return nil, nil
}

func isContractSuffix(sub string, contracts []string) bool {
	if sub == "" {
		return false
	}
	for _, c := range contracts {
		if sub == c || strings.HasSuffix(sub, "/"+c) {
			return true
		}
	}
	return false
}

// GGO002 — explicit endpoint auth policy ----------------------------------

var ggo002 = &analysis.Analyzer{
	Name: "GGO002",
	Doc:  "reports branches that both log with slog.Error* and return the same error (duplicated handling down the call chain)",
	Run:  runSlogDoubleHandle,
}

// runEndpointAuthPolicy implements GGO004 (declared below; the body lives
// beside the shared endpoint helpers).
func runEndpointAuthPolicy(pass *analysis.Pass) (interface{}, error) {
	for _, f := range pass.Files {
		if fileIsTest(pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			fn := coreFuncOf(pass, call)
			if fn == nil || !endpointRegisterName(fn.Name()) {
				return true
			}
			if hasDirectiveNear(pass, call, "ggo:auth-inherited") {
				return true
			}
			if hasAuthOption(pass, call.Args[endpointOptionFrom(call):]) {
				return true
			}
			pattern := endpointPattern(call)
			pass.Reportf(call.Pos(), "endpoint %s %s has no explicit auth policy option", registerVerb(fn.Name()), pattern)
			return true
		})
	}
	return nil, nil
}

func endpointRegisterName(name string) bool {
	switch name {
	case "Get", "Post", "Put", "Patch", "Delete", "Raw":
		return true
	}
	return false
}

// registerVerb maps the registration function to the HTTP verb used in the
// diagnostic reason.
func registerVerb(fn string) string {
	if fn == "Raw" {
		return "ANY"
	}
	return strings.ToUpper(fn)
}

// endpointPattern extracts the string-literal route pattern for diagnostics.
func endpointPattern(call *ast.CallExpr) string {
	if len(call.Args) < 2 {
		return "?"
	}
	if lit, ok := call.Args[1].(*ast.BasicLit); ok {
		return strings.Trim(lit.Value, "`\"")
	}
	return nodeTextInline(call.Args[1])
}

func nodeTextInline(e ast.Expr) string {
	var sb strings.Builder
	if err := printer.Fprint(&sb, token.NewFileSet(), e); err != nil {
		return "?"
	}
	s := sb.String()
	if len(s) > 60 {
		s = s[:57] + "..."
	}
	return s
}

// endpointOptionFrom returns the first variadic option index. Framework
// signature: (router, pattern, handler, opts...). Raw uses the same shape.
func endpointOptionFrom(call *ast.CallExpr) int {
	if len(call.Args) <= 3 {
		return len(call.Args)
	}
	return 3
}

// hasAuthOption scans option expressions for calls to core.Public,
// core.RequireAuth or core.RequirePerm.
func hasAuthOption(pass *analysis.Pass, opts []ast.Expr) bool {
	for _, o := range opts {
		var call *ast.CallExpr
		switch v := o.(type) {
		case *ast.CallExpr:
			call = v
		case *ast.CompositeLit: // static []core.EndpointOption{...}
			for _, el := range v.Elts {
				if c, ok := el.(*ast.CallExpr); ok && isAuthOptionCall(pass, c) {
					return true
				}
			}
			continue
		default:
			continue
		}
		if isAuthOptionCall(pass, call) {
			return true
		}
	}
	return false
}

func isAuthOptionCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	fn := coreFuncOf(pass, call)
	if fn == nil {
		return false
	}
	switch fn.Name() {
	case "Public", "RequireAuth", "RequirePerm":
		return true
	}
	return false
}

// GGO003 — no init() / package-level stateful dependencies ----------------

func (cfg Config) moduleStateRule() *analysis.Analyzer {
	return &analysis.Analyzer{
		Name: "GGO003",
		Doc:  "reports func init() and package-level *sql.DB / *http.Client / redis client declarations in business modules, including their _test.go files (V-3, 2026-12-13); a // ggo:allow comment on the declaration line exempts sanctioned test stubs",
		Flags: newFlagSet(map[string]string{
			"modules-root": cfg.ModulesRoot,
		}),
		Run: runGGO003,
	}
}

// statefulDep matches pointer-to-named types that represent stateful
// external dependencies at package level.
func statefulDep(t types.Type) (display string, blocked bool) {
	ptr, ok := t.(*types.Pointer)
	if !ok {
		return "", false
	}
	named, ok := ptr.Elem().(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return "", false
	}
	pkgPath := named.Obj().Pkg().Path()
	name := named.Obj().Name()
	switch {
	case name == "DB" && pkgPath == "database/sql":
		return "*sql.DB", true
	case name == "Client" && pkgPath == "net/http":
		return "*http.Client", true
	case name == "Client" && strings.Contains(pkgPath, "redis"):
		return "*" + named.Obj().Pkg().Name() + ".Client", true
	}
	return "", false
}

// allowLines records the line numbers of f that carry a ggo:allow exemption
// comment. It is the sanctioned escape hatch for test-only stubs (e.g.
// sql.Register drivers in _test.go files); see AGENTS.md V-3.
func allowLines(pass *analysis.Pass, f *ast.File) map[int]bool {
	allow := make(map[int]bool)
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			if strings.Contains(c.Text, "ggo:allow") {
				allow[pass.Fset.Position(c.Pos()).Line] = true
			}
		}
	}
	return allow
}

func runGGO003(pass *analysis.Pass) (interface{}, error) {
	if p := pass.Pkg.Path(); p == "main" || strings.HasSuffix(p, ".test") {
		// Synthesized test main from a Tests:true load (go list testmain);
		// not a business module. Real module packages live under modules-root
		// and are never package main.
		return nil, nil
	}
	root := moduleImportPath(pass, flagOr(pass, "modules-root", DefaultConfig().ModulesRoot))
	if _, _, inModules := moduleOf(pass.Pkg.Path(), root); !inModules {
		return nil, nil
	}
	for _, f := range pass.Files {
		// V-3（2026-12-13 裁决）：GGO003 覆盖模块内 _test.go。测试桩的合法
		// 例外用带 GGO003 的行注释 ggo:allow 留痕（GGO008/GGO009 各自识别本规则号）。
		allow := allowLines(pass, f)
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if ok && fd.Recv == nil && fd.Name.Name == "init" {
				if allow[pass.Fset.Position(fd.Pos()).Line] || allow[pass.Fset.Position(fd.End()).Line] {
					continue
				}
				pass.Reportf(fd.Pos(), "business modules must not declare func init(): initialization order is implicit and untestable")
				continue
			}
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, spec := range gd.Specs {
				vs, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				if allow[pass.Fset.Position(vs.Pos()).Line] || allow[pass.Fset.Position(vs.End()).Line] {
					continue
				}
				for i, name := range vs.Names {
					var t types.Type
					if vs.Type != nil {
						t = pass.TypesInfo.TypeOf(vs.Type)
					} else if i < len(vs.Values) {
						t = pass.TypesInfo.TypeOf(vs.Values[i])
					}
					if t == nil {
						continue
					}
					if display, blocked := statefulDep(t); blocked {
						pass.Reportf(name.Pos(), "package-level stateful dependency %s (%s) is not allowed; inject it through the module constructor", name.Name, display)
					}
				}
			}
		}
	}
	return nil, nil
}

// GGO004 — endpoint auth policy rule ---------------------------------------

var ggo004 = &analysis.Analyzer{
	Name: "GGO004",
	Doc:  "reports endpoint registrations without an explicit auth policy option (Public/RequireAuth/RequirePerm)",
	Run:  runEndpointAuthPolicy,
}

func runSlogDoubleHandle(pass *analysis.Pass) (interface{}, error) {
	for _, f := range pass.Files {
		if fileIsTest(pass, f) || pass.Pkg.Path() == corePkg {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			ifStmt, ok := n.(*ast.IfStmt)
			if !ok {
				return true
			}
			errObj := errGuardObject(pass, ifStmt)
			if errObj == nil {
				return true
			}
			logged := false
			returned := false
			ast.Inspect(ifStmt.Body, func(b ast.Node) bool {
				switch v := b.(type) {
				case *ast.CallExpr:
					if isSlogErrorCall(pass, v) {
						logged = true
					}
				case *ast.ReturnStmt:
					for _, res := range v.Results {
						if id, ok := res.(*ast.Ident); ok && pass.TypesInfo.ObjectOf(id) == errObj {
							returned = true
						}
					}
				}
				return true
			})
			if logged && returned {
				pass.Reportf(ifStmt.Pos(), "error is logged and returned in the same branch (Single Handling Rule violation): it will be logged once per wrapping layer")
			}
			return true
		})
	}
	return nil, nil
}

// errGuardObject resolves the error identifier guarded by `if err != nil`.
func errGuardObject(pass *analysis.Pass, ifStmt *ast.IfStmt) types.Object {
	bin, ok := ifStmt.Cond.(*ast.BinaryExpr)
	if !ok || bin.Op != token.NEQ || !isNilIdent(bin.Y) {
		return nil
	}
	id, ok := bin.X.(*ast.Ident)
	if !ok || !strings.HasPrefix(id.Name, "err") {
		return nil
	}
	return pass.TypesInfo.ObjectOf(id)
}

func isNilIdent(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "nil"
}

func isSlogErrorCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	sel := unwrapGenericFun(call.Fun)
	if sel == nil {
		return false
	}
	fn, ok := pass.TypesInfo.ObjectOf(sel.Sel).(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "log/slog" {
		return false
	}
	switch fn.Name() {
	case "Error", "ErrorContext":
		return true
	}
	return false
}

// GGO005 — context chain ----------------------------------------------------

var ggo005 = &analysis.Analyzer{
	Name: "GGO005",
	Doc:  "reports context.Background()/context.TODO() calls inside functions that already take a ctx context.Context parameter",
	Run:  runGGO005,
}

func runGGO005(pass *analysis.Pass) (interface{}, error) {
	for _, f := range pass.Files {
		if fileIsTest(pass, f) {
			continue
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || !takesContext(fd) {
				continue
			}
			if excludedFromContextRule(fd) {
				continue
			}
			if hasDirectiveNear(pass, fd, "ggo:detach") {
				continue
			}
			ast.Inspect(fd.Body, func(b ast.Node) bool {
				call, ok := b.(*ast.CallExpr)
				if !ok {
					return true
				}
				sel := unwrapGenericFun(call.Fun)
				if sel == nil {
					return true
				}
				fn, ok := pass.TypesInfo.ObjectOf(sel.Sel).(*types.Func)
				if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "context" {
					return true
				}
				if fn.Name() == "Background" || fn.Name() == "TODO" {
					pass.Reportf(call.Pos(), "context.%s breaks the context chain inside %s: use the ctx parameter (or context.WithoutCancel(ctx) for deliberate detachment)", fn.Name(), fd.Name.Name)
				}
				return true
			})
		}
	}
	return nil, nil
}

func takesContext(fd *ast.FuncDecl) bool {
	if fd.Type.Params == nil {
		return false
	}
	for _, field := range fd.Type.Params.List {
		if isContextType(field.Type) {
			return true
		}
	}
	return false
}

// isContextType reports whether expr denotes context.Context. Without type
// info (plain AST in fixtures without import), fall back to syntactic
// matching of the selector.
func isContextType(expr ast.Expr) bool {
	if sel, ok := expr.(*ast.SelectorExpr); ok {
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == "context" && sel.Sel.Name == "Context" {
			return true
		}
	}
	if id, ok := expr.(*ast.Ident); ok && id.Name == "Context" {
		return true
	}
	return false
}

func excludedFromContextRule(fd *ast.FuncDecl) bool {
	switch {
	case fd.Name.Name == "main":
		return true
	case strings.HasPrefix(fd.Name.Name, "Test"),
		strings.HasPrefix(fd.Name.Name, "Benchmark"),
		strings.HasPrefix(fd.Name.Name, "Fuzz"):
		return true
	}
	return false
}

// GGO006 — http.Client timeout ----------------------------------------------

var ggo006 = &analysis.Analyzer{
	Name: "GGO006",
	Doc:  "reports &http.Client{} literals without Timeout and http.DefaultClient usage",
	Run:  runGGO006,
}

func runGGO006(pass *analysis.Pass) (interface{}, error) {
	for _, f := range pass.Files {
		if fileIsTest(pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.CompositeLit:
				if isHTTPClientType(pass, v.Type) {
					if !hasTimeoutField(v) {
						pass.Reportf(v.Pos(), "http.Client created without a Timeout: a slow downstream will exhaust goroutines and connections")
					}
				}
			case *ast.SelectorExpr:
				if id, ok := v.X.(*ast.Ident); ok && id.Name == "http" && v.Sel.Name == "DefaultClient" {
					obj := pass.TypesInfo.ObjectOf(v.Sel)
					if obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == "net/http" {
						pass.Reportf(v.Pos(), "http.DefaultClient has no Timeout: construct a client with an explicit Timeout instead")
					}
				}
			}
			return true
		})
	}
	return nil, nil
}

func isHTTPClientType(pass *analysis.Pass, expr ast.Expr) bool {
	t := pass.TypesInfo.TypeOf(expr)
	if t == nil {
		return false
	}
	named := func(ty types.Type) *types.Named {
		if n, ok := ty.(*types.Named); ok {
			return n
		}
		if ptr, ok := ty.(*types.Pointer); ok {
			n, _ := ptr.Elem().(*types.Named)
			return n
		}
		return nil
	}(t)
	// Both shapes appear in practice: &http.Client{} types the literal as the
	// value type, *http.Client{} as the pointer type.
	return named != nil && named.Obj().Name() == "Client" &&
		named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "net/http"
}

func hasTimeoutField(lit *ast.CompositeLit) bool {
	for _, elt := range lit.Elts {
		kv, ok := elt.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if id, ok := kv.Key.(*ast.Ident); ok && id.Name == "Timeout" {
			return true
		}
	}
	return false
}

// GGO007 — high-cardinality metric labels -----------------------------------

var ggo007 = &analysis.Analyzer{
	Name: "GGO007",
	Doc:  "reports dynamic identifiers (r.URL.Path, *_id variables) passed into metric label positions",
	Run:  runGGO007,
}

var highCardinalityName = regexp.MustCompile(`(?i)^(user|order|trace|request|session)[_]?id$`)

func runGGO007(pass *analysis.Pass) (interface{}, error) {
	for _, f := range pass.Files {
		if fileIsTest(pass, f) {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			labelArgs, ok := metricLabelArgs(pass, call)
			if !ok {
				return true
			}
			for _, arg := range labelArgs {
				if reason, bad := highCardinalityArg(pass, arg); bad {
					pass.Reportf(arg.Pos(), "high-cardinality metric label (%s): unbounded values will explode metric cardinality", reason)
				}
			}
			return true
		})
	}
	return nil, nil
}

// metricLabelArgs decides whether call writes metric labels and returns the
// argument positions carrying label values.
func metricLabelArgs(pass *analysis.Pass, call *ast.CallExpr) ([]ast.Expr, bool) {
	sel := unwrapGenericFun(call.Fun)
	if sel == nil {
		return nil, false
	}
	fn, ok := pass.TypesInfo.ObjectOf(sel.Sel).(*types.Func)
	if !ok || fn.Pkg() == nil {
		return nil, false
	}
	path := fn.Pkg().Path()
	switch {
	case fn.Name() == "WithLabelValues" && strings.HasSuffix(path, "client_golang/prometheus"):
		return call.Args, true
	case strings.HasSuffix(path, "otel/attribute"):
		switch fn.Name() {
		case "String", "Stringer", "Int", "Int64", "Float", "Float64", "Bool":
			// attribute.String(key, value): the value position is index 1.
			if len(call.Args) >= 2 {
				return call.Args[1:], true
			}
		}
	}
	return nil, false
}

func highCardinalityArg(pass *analysis.Pass, arg ast.Expr) (string, bool) {
	if sel, ok := arg.(*ast.SelectorExpr); ok {
		// Root the selector chain: r.URL.Path → root = r.URL, leaf = Path.
		root := sel
		for {
			next, ok := root.X.(*ast.SelectorExpr)
			if !ok {
				break
			}
			root = next
		}
		if id, ok := root.X.(*ast.Ident); ok && id.Name == "r" {
			leaf := sel.Sel.Name
			switch {
			case leaf == "RequestURI":
				return "r.RequestURI", true
			case leaf == "Path" && isURLSelector(pass, root):
				return "r.URL.Path", true
			}
		}
	}
	if id, ok := arg.(*ast.Ident); ok && highCardinalityName.MatchString(id.Name) {
		return id.Name, true
	}
	return "", false
}

// isURLSelector verifies the chain segment before .Path is http.Request.URL
// (via type info), not an unrelated struct field.
func isURLSelector(pass *analysis.Pass, seg *ast.SelectorExpr) bool {
	if seg.Sel.Name != "URL" {
		return false
	}
	obj := pass.TypesInfo.ObjectOf(seg.Sel)
	if obj == nil {
		// No type info (e.g. name shadowing): fall back to the identifier.
		id, ok := seg.X.(*ast.Ident)
		return ok && id.Name == "r"
	}
	if v, ok := obj.(*types.Var); ok && v.Type() != nil {
		// The URL selector is the field itself: its type is *url.URL, not the
		// surrounding *http.Request.
		s := types.TypeString(v.Type(), nil)
		return s == "*net/url.URL" || s == "net/url.URL"
	}
	return false
}

// GGO008 — constructors with validation use functional options -----------

var ggo008 = &analysis.Analyzer{
	Name: "GGO008",
	Doc:  "reports exported constructors that return error without functional options (optional leading context.Context then opts ...Option) (V-1, 2026-12-15)",
	Run:  runGGO008,
}

func runGGO008(pass *analysis.Pass) (interface{}, error) {
	for _, f := range pass.Files {
		if fileIsTest(pass, f) {
			continue
		}
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || !isConstructorName(fd.Name.Name) {
				continue
			}
			obj, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func)
			if !ok {
				continue
			}
			sig, ok := obj.Type().(*types.Signature)
			if !ok || !hasErrorResult(sig) {
				continue // constructors without validation/error reporting are out of scope
			}
			if functionalOptionsShape(sig) {
				continue
			}
			if hasDirectiveNear(pass, fd, "ggo:allow GGO008") {
				continue
			}
			pass.Reportf(fd.Pos(), "constructor %s returns error without functional options; use NewX(opts ...XOption) (*X, error) so validation failures surface as errors", fd.Name.Name)
		}
	}
	return nil, nil
}

func isConstructorName(name string) bool {
	return ast.IsExported(name) && strings.HasPrefix(name, "New") && len(name) > len("New")
}

func hasErrorResult(sig *types.Signature) bool {
	errT := types.Universe.Lookup("error").Type()
	res := sig.Results()
	for i := 0; i < res.Len(); i++ {
		if types.Identical(res.At(i).Type(), errT) {
			return true
		}
	}
	return false
}

// functionalOptionsShape accepts NewX(opts ...Option) or
// NewX(ctx context.Context, opts ...Option), and requires error as the last
// result. Option must be a function-typed element (functional option).
func functionalOptionsShape(sig *types.Signature) bool {
	params := sig.Params()
	n := params.Len()
	if n == 0 {
		return false
	}
	if !sig.Variadic() {
		return false
	}
	opts := params.At(n - 1)
	elem, ok := opts.Type().(*types.Slice)
	if !ok {
		return false
	}
	if _, ok := elem.Elem().Underlying().(*types.Signature); !ok {
		return false
	}
	if n-1 > 1 {
		return false
	}
	for i := 0; i < n-1; i++ {
		if !isContextContextType(params.At(i).Type()) {
			return false
		}
	}
	res := sig.Results()
	if res.Len() == 0 {
		return false
	}
	return types.Identical(res.At(res.Len()-1).Type(), types.Universe.Lookup("error").Type())
}

func isContextContextType(t types.Type) bool {
	named, ok := t.(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "context" && named.Obj().Name() == "Context"
}

// GGO009 — hot-path reflection ---------------------------------------------

var ggo009 = &analysis.Analyzer{
	Name: "GGO009",
	Doc:  "reports reflection API calls on the core request hot path (inside function literals or request-path functions); startup plan compilation is allowed; // ggo:allow GGO009 on the line exempts registered residuals (V-2, 2026-12-15)",
	Flags: newFlagSet(map[string]string{
		"hot-packages": corePkg,
	}),
	Run: runGGO009,
}

func runGGO009(pass *analysis.Pass) (interface{}, error) {
	hotPkgs := splitList(flagOr(pass, "hot-packages", corePkg))
	if !inPackageList(pass.Pkg.Path(), hotPkgs) {
		return nil, nil
	}
	for _, f := range pass.Files {
		if fileIsTest(pass, f) {
			continue
		}
		allow := allowRuleLines(pass, f, "GGO009")
		reported := make(map[int]bool)
		report := func(call *ast.CallExpr) {
			line := pass.Fset.Position(call.Pos()).Line
			if reported[line] || allow[line] {
				return
			}
			reported[line] = true
			pass.Reportf(call.Pos(), "reflection API used on request hot path; compile binding/validation plans at startup instead")
		}
		// Runtime callbacks: any reflect call inside a function literal.
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.FuncLit)
			if !ok {
				return true
			}
			ast.Inspect(lit.Body, func(m ast.Node) bool {
				if call, ok := m.(*ast.CallExpr); ok && isReflectCall(pass, call) {
					report(call)
				}
				return true
			})
			return true
		})
		// Request-path functions: hot names or explicit HTTP serving types.
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil || !isHotPathFunc(pass, fd) {
				continue
			}
			ast.Inspect(fd.Body, func(m ast.Node) bool {
				if call, ok := m.(*ast.CallExpr); ok && isReflectCall(pass, call) {
					report(call)
				}
				return true
			})
		}
	}
	return nil, nil
}

func inPackageList(path string, pkgs []string) bool {
	for _, p := range pkgs {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	return false
}

func allowRuleLines(pass *analysis.Pass, f *ast.File, rule string) map[int]bool {
	allow := make(map[int]bool)
	for _, cg := range f.Comments {
		for _, c := range cg.List {
			if strings.Contains(c.Text, "ggo:allow") && strings.Contains(c.Text, rule) {
				allow[pass.Fset.Position(c.Pos()).Line] = true
			}
		}
	}
	return allow
}

func isReflectCall(pass *analysis.Pass, call *ast.CallExpr) bool {
	fun := call.Fun
	for {
		switch f := fun.(type) {
		case *ast.ParenExpr:
			fun = f.X
			continue
		case *ast.IndexExpr:
			fun = f.X
			continue
		case *ast.IndexListExpr:
			fun = f.X
			continue
		}
		break
	}
	sel, ok := fun.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	obj := pass.TypesInfo.ObjectOf(sel.Sel)
	return obj != nil && obj.Pkg() != nil && obj.Pkg().Path() == "reflect"
}

func isHotPathFunc(pass *analysis.Pass, fd *ast.FuncDecl) bool {
	switch fd.Name.Name {
	case "ServeHTTP", "dispatch", "dispatchTemplate", "bind", "validate", "validateWithContext",
		"decodeJSON", "writeSuccess", "writeError", "writeJSONOK", "writeHealth", "handleReadyz", "Handler":
		return true
	}
	obj, ok := pass.TypesInfo.Defs[fd.Name].(*types.Func)
	if !ok {
		return false
	}
	sig, ok := obj.Type().(*types.Signature)
	if !ok {
		return false
	}
	params := sig.Params()
	for i := 0; i < params.Len(); i++ {
		if isHTTPHotParam(params.At(i).Type()) {
			return true
		}
	}
	return false
}

func isHTTPHotParam(t types.Type) bool {
	if ptr, ok := t.(*types.Pointer); ok {
		named, ok := ptr.Elem().(*types.Named)
		return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "net/http" && named.Obj().Name() == "Request"
	}
	named, ok := t.(*types.Named)
	return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "net/http" && named.Obj().Name() == "ResponseWriter"
}

// All returns the built-in analyzers in stable rule order.
func All() []*analysis.Analyzer {
	return DefaultConfig().analyzers()
}

func (cfg Config) analyzers() []*analysis.Analyzer {
	return []*analysis.Analyzer{cfg.moduleBoundaryRule(), ggo002, cfg.moduleStateRule(), ggo004, ggo005, ggo006, ggo007, ggo008, ggo009}
}
