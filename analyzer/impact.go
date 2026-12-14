package analyzer

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
)

// ChangeImpact traces a unified diff back to the candidate endpoints, tests
// and reference chains it may affect (R4, docs/roadmap-phase-6.md). It never
// executes the analyzed program. The report is a conservative reference
// list: recommended tests only decide what to run first, the full gate still
// runs unchanged. Dynamically registered handlers and interface dispatch
// cannot be enumerated statically; those cases are reported as Unknown with
// the reason instead of being silently dropped.

type ImpactOptions struct {
	Root  string // module root of the analyzed project
	Patch string // unified diff text (git-style a/ b/ prefixes tolerated)
}

type ImpactEndpoint struct {
	Method  string // GET/POST/... (Raw carries its explicit method)
	Pattern string // route pattern as written at the registration site
	Handler string // package-qualified function or method backing it
	Chain   string // seed <- ... <- handler reference chain, seed first
}

type ImpactTest struct {
	Name string
	File string
}

type ImpactUnknown struct {
	Symbol string // endpoint "METHOD pattern" or changed symbol
	Reason string // why the affected set cannot be enumerated statically
}

type ImpactReport struct {
	ChangedFiles []string
	ChangedDecls []string // declarations (funcs/types/constants) touched by hunks
	Endpoints    []ImpactEndpoint
	Tests        []ImpactTest
	Unknown      []ImpactUnknown
	Notes        []string
}

// routeNames are the registration methods R4 recognizes. A pattern is the
// first string-literal argument whose value starts with "/"; for Raw the
// HTTP method is argument 0, for the others it is the selector name.
var routeNames = map[string]bool{
	"Get": true, "Post": true, "Put": true, "Patch": true, "Delete": true, "Raw": true,
}

// AnalyzeChangeImpact loads the module below opt.Root and traces opt.Patch.
func AnalyzeChangeImpact(opt ImpactOptions) (*ImpactReport, error) {
	if opt.Root == "" {
		opt.Root = "."
	}
	rootAbs, err := filepath.Abs(opt.Root)
	if err != nil {
		return nil, err
	}
	changed, err := parseUnifiedPatch(opt.Patch)
	if err != nil {
		return nil, err
	}
	if len(changed) == 0 {
		return &ImpactReport{Notes: []string{"patch carries no hunks; nothing to trace"}}, nil
	}

	conf := &packages.Config{
		Dir:  rootAbs,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
	}
	pkgs, err := packages.Load(conf, "./...")
	if err != nil {
		return nil, fmt.Errorf("impact: load packages: %w", err)
	}
	for _, p := range pkgs {
		if len(p.Errors) > 0 {
			return nil, fmt.Errorf("impact: package %s: %v", p.PkgPath, p.Errors[0])
		}
	}
	fset := token.NewFileSet()
	if len(pkgs) > 0 {
		fset = pkgs[0].Fset
	}

	w := &impactWalker{root: rootAbs, fset: fset}
	// Index every package: spans, edges, references, route registrations.
	for _, p := range pkgs {
		w.pkg = p
		w.walkPackage()
	}

	// Declarations touched by the patch.
	seenDecl := map[string]bool{}
	var seeds []string
	for rel, lines := range changed {
		wantAbs := filepath.ToSlash(filepath.Join(rootAbs, rel))
		for _, p := range pkgs {
			for _, f := range p.Syntax {
				path := filepath.ToSlash(fset.Position(f.Pos()).Filename)
				if path != wantAbs {
					continue
				}
				ast.Inspect(f, func(n ast.Node) bool {
					var names []*ast.Ident
					var isFunc bool
					switch v := n.(type) {
					case *ast.FuncDecl:
						names = []*ast.Ident{v.Name}
						isFunc = true
					case *ast.TypeSpec:
						names = []*ast.Ident{v.Name}
					case *ast.ValueSpec:
						names = v.Names
					default:
						return true
					}
					if !touchesLine(fset, n, lines) {
						return true
					}
					for _, nm := range names {
						sym := p.PkgPath + "." + nm.Name
						if !seenDecl[sym] {
							seenDecl[sym] = true
							w.changedDecls = append(w.changedDecls, sym)
						}
						if isFunc {
							seeds = append(seeds, sym)
						}
					}
					return true
				})
			}
		}
	}

	// Non-function declarations (types, constants, variables) enter through
	// the functions that reference their names.
	for _, d := range w.changedDecls {
		short := impShort(d)
		if _, ok := w.funcDecls[short]; ok {
			seeds = append(seeds, d)
			continue
		}
		for _, s := range w.nameRefs[short] {
			if s.caller != "" {
				seeds = append(seeds, s.caller)
			}
		}
	}

	// Direct hits: hunks inside a registration call affect that endpoint
	// outright (e.g. editing the permission option).
	var directRoutes []impRoute
	for rel, lines := range changed {
		for _, rt := range w.routes {
			if rt.rel != rel {
				continue
			}
			for ln := range lines {
				if rt.lines[ln] {
					directRoutes = append(directRoutes, rt)
					break
				}
			}
		}
	}

	// Reverse closure over the static call graph (BFS from the seeds).
	closure := map[string]string{} // symbol -> chain from the nearest seed
	queue := dedup(seeds)
	for _, s := range queue {
		closure[s] = s
	}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for caller := range w.callers[cur] {
			if _, ok := closure[caller]; ok {
				continue
			}
			closure[caller] = caller + " <- " + closure[cur]
			queue = append(queue, caller)
		}
	}

	rep := &ImpactReport{Notes: []string{
		"reference list only: recommended tests decide run order, the full gate still runs unchanged",
	}}
	for f := range changed {
		rep.ChangedFiles = append(rep.ChangedFiles, f)
	}
	rep.ChangedDecls = dedup(w.changedDecls)
	if len(seeds) == 0 {
		rep.Notes = append(rep.Notes, "no function/type/constant declaration is touched by the hunks")
	}

	// Endpoints: direct hunk hits plus handlers inside the closure.
	seenEP := map[string]bool{}
	addEndpoint := func(rt impRoute) {
		key := rt.method + " " + rt.pattern
		if seenEP[key] {
			return
		}
		seenEP[key] = true
		chain := ""
		if rt.handler != "" {
			chain = closure[rt.handler]
		}
		rep.Endpoints = append(rep.Endpoints, ImpactEndpoint{Method: rt.method, Pattern: rt.pattern, Handler: rt.handler, Chain: chain})
	}
	for _, rt := range directRoutes {
		addEndpoint(rt)
	}
	for _, rt := range w.routes {
		key := rt.method + " " + rt.pattern
		if seenEP[key] || rt.handler == "" {
			if !seenEP[key] && rt.handler == "" {
				// Dynamic registration is reported only when the closure
				// relates to it (the handler-producing call is in the chain).
				related := rt.dynSym != "" && closure[rt.dynSym] != ""
				if related {
					seenEP[key] = true
					rep.Unknown = append(rep.Unknown, ImpactUnknown{Symbol: key, Reason: rt.unknown})
				}
			}
			continue
		}
		if _, ok := closure[rt.handler]; ok {
			addEndpoint(rt)
		}
	}

	// Interface dispatch over closure member names is not enumerable.
	for sym := range closure {
		short := impShort(sym)
		if sites := w.dynamic[short]; len(sites) > 0 {
			rep.Unknown = append(rep.Unknown, ImpactUnknown{
				Symbol: sym,
				Reason: fmt.Sprintf("interface dispatch: %d call site(s) invoke method %q through an interface value (first at %s); callers are not statically enumerable", len(sites), short, sites[0].pos),
			})
		}
	}

	tests, err := collectImpactTests(rootAbs, closure, rep.ChangedDecls)
	if err != nil {
		return nil, err
	}
	rep.Tests = tests

	sort.Slice(rep.Endpoints, func(i, j int) bool {
		return rep.Endpoints[i].Method+rep.Endpoints[i].Pattern < rep.Endpoints[j].Method+rep.Endpoints[j].Pattern
	})
	sort.Slice(rep.Tests, func(i, j int) bool {
		return rep.Tests[i].Name < rep.Tests[j].Name
	})
	sort.Slice(rep.Unknown, func(i, j int) bool {
		return rep.Unknown[i].Symbol < rep.Unknown[j].Symbol
	})
	sort.Strings(rep.ChangedFiles)
	sort.Strings(rep.ChangedDecls)
	return rep, nil
}

// impRoute is one recognized endpoint registration site.
type impRoute struct {
	method, pattern string
	handler         string // resolved symbol, "" when dynamic
	dynSym          string // symbol produced by a dynamic handler call, "" when none
	unknown         string // set when handler == ""
	rel             string
	lines           map[int]bool
}

type impSite struct {
	caller string
	pos    string
}

type impactWalker struct {
	root string
	fset *token.FileSet
	pkg  *packages.Package

	funcDecls map[string]bool            // short name -> declared as a function
	callees   map[string]map[string]bool // caller -> callees
	callers   map[string]map[string]bool // callee -> callers
	dynamic   map[string][]impSite       // method name -> interface-dispatch sites
	nameRefs  map[string][]impSite       // object name -> reference sites
	routes    []impRoute
	fileOfSym map[string]string // symbol -> declaring file (rel)

	changedDecls []string
}

func (w *impactWalker) walkPackage() {
	if w.funcDecls == nil {
		w.funcDecls = map[string]bool{}
		w.callees = map[string]map[string]bool{}
		w.callers = map[string]map[string]bool{}
		w.dynamic = map[string][]impSite{}
		w.nameRefs = map[string][]impSite{}
		w.fileOfSym = map[string]string{}
	}
	scope := w.pkg.Types.Scope()
	for _, f := range w.pkg.Syntax {
		path := filepath.ToSlash(w.fset.Position(f.Pos()).Filename)
		rel := relTo(w.root, path)
		callFuns := map[ast.Expr]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			if ce, ok := n.(*ast.CallExpr); ok {
				callFuns[ce.Fun] = true
			}
			return true
		})
		for _, d := range f.Decls {
			fd, isFn := d.(*ast.FuncDecl)
			caller := ""
			if isFn {
				caller = w.pkg.PkgPath + "." + fd.Name.Name
				w.funcDecls[fd.Name.Name] = true
				w.fileOfSym[caller] = rel
			} else if gd, ok := d.(*ast.GenDecl); ok && len(gd.Specs) > 0 {
				if ts, ok := gd.Specs[0].(*ast.TypeSpec); ok {
					w.fileOfSym[w.pkg.PkgPath+"."+ts.Name.Name] = rel
				}
			}
			ast.Inspect(d, func(n ast.Node) bool {
				if isFn && n == ast.Node(fd) {
					return true // descend past the declaration itself
				}
				switch v := n.(type) {
				case *ast.CallExpr:
					if sel, ok := v.Fun.(*ast.SelectorExpr); ok && routeNames[sel.Sel.Name] {
						if rt := w.readRoute(v, sel.Sel.Name, rel); rt != nil {
							w.routes = append(w.routes, *rt)
						}
					}
					w.edge(v.Fun, caller, rel)
				case *ast.SelectorExpr:
					if !callFuns[v] {
						w.edge(v, caller, rel) // method value passed around
					}
				case *ast.Ident:
					w.recordRef(v, caller, rel, scope)
				}
				return true
			})
		}
	}
}

// recordRef stores where a package-level object name is referenced.
func (w *impactWalker) recordRef(v *ast.Ident, caller, rel string, pkgScope *types.Scope) {
	obj := w.pkg.TypesInfo.ObjectOf(v)
	if obj == nil {
		return
	}
	keep := false
	switch o := obj.(type) {
	case *types.Func:
		keep = true
	case *types.TypeName:
		keep = true
	case *types.Const:
		keep = o.Parent() == pkgScope
	case *types.Var:
		keep = o.Parent() == pkgScope
	}
	if !keep {
		return
	}
	pos := rel + ":" + itoa(posLine(w.fset, v.Pos()))
	w.nameRefs[obj.Name()] = append(w.nameRefs[obj.Name()], impSite{caller: caller, pos: pos})
}

// edge records caller->callee edges and interface-dispatch sites.
func (w *impactWalker) edge(fun ast.Expr, caller, rel string) {
	add := func(callee string) {
		if callee == "" || caller == "" || caller == callee {
			return
		}
		if w.callees[caller] == nil {
			w.callees[caller] = map[string]bool{}
		}
		w.callees[caller][callee] = true
		if w.callers[callee] == nil {
			w.callers[callee] = map[string]bool{}
		}
		w.callers[callee][caller] = true
	}
	switch v := fun.(type) {
	case *ast.Ident:
		obj := w.pkg.TypesInfo.ObjectOf(v)
		if fn, ok := obj.(*types.Func); ok && fn.Pkg() != nil {
			add(fn.Pkg().Path() + "." + fn.Name())
		}
	case *ast.SelectorExpr:
		sel, ok := w.pkg.TypesInfo.Selections[v]
		if !ok {
			// Qualified identifier pkg.F (no selection).
			if obj, ok := w.pkg.TypesInfo.ObjectOf(v.Sel).(*types.Func); ok && obj.Pkg() != nil {
				add(obj.Pkg().Path() + "." + obj.Name())
			}
			return
		}
		base := unwrapPtr(sel.Recv())
		if _, isIface := base.Underlying().(*types.Interface); isIface {
			pos := rel + ":" + itoa(posLine(w.fset, v.Pos()))
			w.dynamic[v.Sel.Name] = append(w.dynamic[v.Sel.Name], impSite{caller: caller, pos: pos})
			return
		}
		if named, ok := base.(*types.Named); ok && named.Obj() != nil && named.Obj().Pkg() != nil {
			add(named.Obj().Pkg().Path() + "." + v.Sel.Name)
		}
	}
}

// readRoute extracts method/pattern/handler from one registration call.
func (w *impactWalker) readRoute(call *ast.CallExpr, selName, rel string) *impRoute {
	rt := &impRoute{method: strings.ToUpper(selName), rel: rel, lines: callLines(w.fset, call)}
	if selName == "Raw" && len(call.Args) > 0 {
		if m, ok := unquoteLit(call.Args[0]); ok {
			rt.method = strings.ToUpper(m)
		}
	}
	patternIdx := -1
	for i, a := range call.Args {
		v, ok := unquoteLit(a)
		if !ok || !strings.HasPrefix(v, "/") {
			continue
		}
		patternIdx = i
		rt.pattern = v
		break
	}
	if patternIdx < 0 || patternIdx+1 >= len(call.Args) {
		return nil // not a route registration we can read
	}
	h := call.Args[patternIdx+1]
	pos := rel + ":" + itoa(posLine(w.fset, h.Pos()))
	switch hv := h.(type) {
	case *ast.SelectorExpr:
		if sel, ok := w.pkg.TypesInfo.Selections[hv]; ok {
			base := unwrapPtr(sel.Recv())
			if named, ok := base.(*types.Named); ok && named.Obj() != nil && named.Obj().Pkg() != nil {
				rt.handler = named.Obj().Pkg().Path() + "." + hv.Sel.Name
				return rt
			}
		}
		if obj, ok := w.pkg.TypesInfo.ObjectOf(hv.Sel).(*types.Func); ok && obj.Pkg() != nil {
			rt.handler = obj.Pkg().Path() + "." + obj.Name()
			return rt
		}
	case *ast.Ident:
		if obj, ok := w.pkg.TypesInfo.ObjectOf(hv).(*types.Func); ok && obj.Pkg() != nil {
			rt.handler = obj.Pkg().Path() + "." + obj.Name()
			return rt
		}
	case *ast.CallExpr:
		// handler produced by a call (e.g. dynamicHandler()): remember the
		// producing symbol so the report can tell when a patch relates.
		if id, ok := hv.Fun.(*ast.Ident); ok {
			if obj, ok := w.pkg.TypesInfo.ObjectOf(id).(*types.Func); ok && obj.Pkg() != nil {
				rt.dynSym = obj.Pkg().Path() + "." + obj.Name()
			}
		}
	}
	rt.unknown = "dynamic registration: handler value at " + pos + " is not statically resolvable"
	return rt
}

func unwrapPtr(t types.Type) types.Type {
	for {
		p, ok := t.(*types.Pointer)
		if !ok {
			return t
		}
		t = p.Elem()
	}
}

func unquoteLit(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	v, err := strconv.Unquote(lit.Value)
	if err != nil {
		return "", false
	}
	return v, true
}

func callLines(fset *token.FileSet, call *ast.CallExpr) map[int]bool {
	s, e := posLine(fset, call.Pos()), posLine(fset, call.End())
	m := map[int]bool{}
	for i := s; i <= e; i++ {
		m[i] = true
	}
	return m
}

func touchesLine(fset *token.FileSet, n ast.Node, lines map[int]bool) bool {
	s, e := posLine(fset, n.Pos()), posLine(fset, n.End())
	for ln := range lines {
		if ln >= s && ln <= e {
			return true
		}
	}
	return false
}

func posLine(fset *token.FileSet, p token.Pos) int {
	if p == token.NoPos {
		return 0
	}
	return fset.Position(p).Line
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte(48 + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func impShort(sym string) string {
	if i := strings.LastIndex(sym, "."); i >= 0 {
		return sym[i+1:]
	}
	return sym
}

func dedup(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return out
}

// collectImpactTests parses *_test.go files and reports test functions that
// reference any closure member (or changed declaration) by name.
func collectImpactTests(root string, closure map[string]string, changedDecls []string) ([]ImpactTest, error) {
	interest := map[string]bool{}
	for sym := range closure {
		interest[impShort(sym)] = true
	}
	for _, d := range changedDecls {
		interest[impShort(d)] = true
	}
	var out []ImpactTest
	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch filepath.Base(path) {
			case "testdata", ".git", "vendor", "node_modules", ".gomodcache", ".gocache":
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		fset := token.NewFileSet()
		f, perr := parser.ParseFile(fset, path, nil, 0)
		if perr != nil {
			return nil // unparseable test file: skip, do not fail the report
		}
		var cur string
		hit := map[string]bool{}
		ast.Inspect(f, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.FuncDecl:
				if v.Recv == nil {
					cur = v.Name.Name
				}
			case *ast.Ident:
				if cur != "" && strings.HasPrefix(cur, "Test") && interest[v.Name] {
					hit[cur] = true
				}
			}
			return true
		})
		for name := range hit {
			out = append(out, ImpactTest{Name: name, File: d.Name()})
		}
		return nil
	})
	if walkErr != nil {
		return nil, fmt.Errorf("impact: walk tests: %w", walkErr)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// parseUnifiedPatch maps each touched file to its changed new-file line set.
func parseUnifiedPatch(patch string) (map[string]map[int]bool, error) {
	out := map[string]map[int]bool{}
	file := ""
	inHunk := false
	newLine := 0
	for _, line := range strings.Split(patch, "\n") {
		switch {
		case strings.HasPrefix(line, "+++ "):
			name := strings.TrimPrefix(line, "+++ ")
			name = strings.TrimPrefix(name, "b/")
			if i := strings.IndexByte(name, 9); i >= 0 { // tab separator
				name = name[:i]
			}
			if name != "/dev/null" {
				file = filepath.ToSlash(name)
			} else {
				file = ""
			}
			inHunk = false
		case strings.HasPrefix(line, "--- "):
			inHunk = false
		case strings.HasPrefix(line, "@@"):
			header := line
			plus := strings.Index(header, "+")
			if plus < 0 {
				return nil, fmt.Errorf("impact: malformed hunk header: %s", header)
			}
			rest := header[plus+1:]
			num := ""
			for _, c := range rest {
				if c >= 48 && c <= 57 {
					num += string(c)
				} else {
					break
				}
			}
			n, err := strconv.Atoi(num)
			if err != nil {
				return nil, fmt.Errorf("impact: malformed hunk header: %s", header)
			}
			newLine = n
			inHunk = true
		case inHunk && len(line) > 0 && (line[0] == 32 || line[0] == 43 || line[0] == 45 || line[0] == 92):
			// context(32)/add(43)/del(45)/no-newline(92)
			if line[0] == 32 || line[0] == 43 {
				if file != "" {
					if out[file] == nil {
						out[file] = map[int]bool{}
					}
					out[file][newLine] = true
				}
				newLine++
			}
		case inHunk && line == "":
			// An empty line cannot be hunk content (git emits a single space
			// for empty context lines); treat it as the end of the hunk.
			inHunk = false
		case inHunk:
			inHunk = false
		}
	}
	for f, lines := range out {
		if len(lines) == 0 {
			delete(out, f)
		}
	}
	return out, nil
}
