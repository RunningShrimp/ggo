package analyzer

import (
	"go/ast"
	"go/constant"
	"go/types"
	"iter"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"
)

const (
	moduleRoot       = "github.com/RunningShrimp/ggo/"
	grpcTransport    = moduleRoot + "contrib/transport/grpc"
	connectTransport = moduleRoot + "contrib/transport/connect"
)

func calls(p *analysis.Pass, root ast.Node) iter.Seq2[*ast.CallExpr, *types.Func] {
	return func(yield func(*ast.CallExpr, *types.Func) bool) {
		for n := range ast.Preorder(root) {
			if c, ok := n.(*ast.CallExpr); ok {
				if f, ok := typeutil.Callee(p.TypesInfo, c).(*types.Func); ok && f.Pkg() != nil && !yield(c, f) {
					return
				}
			}
		}
	}
}

func localBody(p *analysis.Pass, obj types.Object) *ast.BlockStmt {
	if obj != nil && obj.Pkg() == p.Pkg {
		if file := fileOf(p, obj.Pos()); file != nil {
			for _, d := range file.Decls {
				if f, ok := d.(*ast.FuncDecl); ok && f.Name.Pos() == obj.Pos() {
					return f.Body
				}
			}
		}
	}
	return nil
}

func textConst(p *analysis.Pass, x ast.Expr) string {
	if v := p.TypesInfo.Types[x].Value; v != nil && v.Kind() == constant.String {
		return constant.StringVal(v)
	}
	return ""
}

func policy(p *analysis.Pass, x ast.Expr) bool {
	var kind, perm string
	for n := range ast.Preorder(x) {
		if kv, ok := n.(*ast.KeyValueExpr); ok {
			switch exprText(kv.Key) {
			case "Policy":
				if v := p.TypesInfo.Types[kv.Value].Value; v != nil {
					kind = v.ExactString()
				}
			case "Perm":
				perm = strings.TrimSpace(textConst(p, kv.Value))
			}
		}
	}
	return kind == "1" || kind == "2" || kind == "3" && perm != ""
}

func resolveFuncBody(p *analysis.Pass, e ast.Expr) *ast.BlockStmt {
	switch v := ast.Unparen(e).(type) {
	case *ast.FuncLit:
		return v.Body
	case *ast.Ident:
		return localBody(p, p.TypesInfo.ObjectOf(v))
	case *ast.SelectorExpr:
		return localBody(p, p.TypesInfo.ObjectOf(v.Sel))
	}
	return nil
}

func grpcPolicies(p *analysis.Pass, c *ast.CallExpr) {
	allowed := map[string]bool{}
	var regs []ast.Node
	for opt, f := range calls(p, c) {
		if !isPkg(f, grpcTransport, true) {
			continue
		}
		switch f.Name() {
		case "WithMethodPolicy":
			if len(opt.Args) == 2 {
				allowed[textConst(p, opt.Args[0])] = policy(p, opt.Args[1])
			}
		case "WithRegister":
			if len(opt.Args) == 0 {
				continue
			}
			body := resolveFuncBody(p, opt.Args[0])
			if body == nil {
				p.Reportf(c.Pos(), "cannot verify gRPC auth policy for dynamic registration")
				continue
			}
			regs = append(regs, body)
		}
	}
	checkReg := func(call *ast.CallExpr, f *types.Func) bool {
		service := strings.TrimSuffix(strings.TrimPrefix(f.Name(), "Register"), "Server")
		if len(call.Args) != 2 || f.Signature().Params().Len() != 2 || f.Name() != "Register"+service+"Server" {
			return false
		}
		if isPkg(f, "google.golang.org/grpc/health/grpc_health_v1", true) || isPkg(f, "google.golang.org/grpc/reflection", true) {
			return true
		}
		impl := f.Signature().Params().At(1).Type()
		methods := types.NewMethodSet(impl)
		if actual := p.TypesInfo.TypeOf(call.Args[1]); methods.Len() == 0 && actual != nil {
			methods = types.NewMethodSet(actual)
		}
		for i := range methods.Len() {
			m := methods.At(i).Obj().Name()
			if !ast.IsExported(m) {
				continue
			}
			suffix := "." + service + "/" + m
			path := "/" + service + "/" + m
			ok := allowed[path]
			if v, yes := f.Pkg().Scope().Lookup(service + "_" + m + "_FullMethodName").(*types.Const); yes {
				path = constant.StringVal(v.Val())
				ok = allowed[path]
			} else {
				for k, valid := range allowed {
					ok = ok || valid && strings.HasSuffix(k, suffix)
				}
			}
			if !ok {
				p.Reportf(c.Pos(), "missing gRPC auth policy for %s", path)
			}
		}
		return true
	}
	var scanReg func(ast.Node, int, map[types.Object]bool)
	scanReg = func(body ast.Node, depth int, seen map[types.Object]bool) {
		for call, f := range calls(p, body) {
			if checkReg(call, f) {
				continue
			}
			if depth > 0 && !seen[f] {
				seen[f] = true
				if sub := localBody(p, f); sub != nil {
					scanReg(sub, depth-1, seen)
				}
			}
		}
	}
	for _, body := range regs {
		scanReg(body, 2, map[types.Object]bool{})
	}
}

func connectHandlerInfo(p *analysis.Pass, e ast.Expr, scope *ast.BlockStmt) (prefix string, methods []string, ok bool) {
	var call *ast.CallExpr
	switch v := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		call = v
	case *ast.Ident:
		obj := p.TypesInfo.ObjectOf(v)
		if scope != nil && obj != nil {
			ast.Inspect(scope, func(n ast.Node) bool {
				if as, isAs := n.(*ast.AssignStmt); isAs && len(as.Rhs) == 1 {
					if rc, isCall := as.Rhs[0].(*ast.CallExpr); isCall {
						for _, lhs := range as.Lhs {
							if id, isID := lhs.(*ast.Ident); isID && p.TypesInfo.ObjectOf(id) == obj {
								call = rc
							}
						}
					}
				}
				return call == nil
			})
		}
	}
	if call == nil || len(call.Args) == 0 {
		return "", nil, false
	}
	fn, _ := funcObj(p, call)
	if fn == nil || fn.Pkg() == nil || !strings.HasPrefix(fn.Name(), "New") || !strings.HasSuffix(fn.Name(), "Handler") {
		return "", nil, false
	}
	svc := strings.TrimSuffix(strings.TrimPrefix(fn.Name(), "New"), "Handler")
	sig := fn.Signature()
	if sig.Results().Len() < 2 {
		return "", nil, false
	}
	mset := types.NewMethodSet(sig.Params().At(0).Type())
	for i := range mset.Len() {
		if m := mset.At(i).Obj().Name(); ast.IsExported(m) && !strings.HasPrefix(m, "Unimplemented") {
			methods = append(methods, m)
		}
	}
	if c, yes := fn.Pkg().Scope().Lookup(svc + "Name").(*types.Const); yes && c.Val().Kind() == constant.String {
		prefix = "/" + constant.StringVal(c.Val()) + "/"
	}
	return prefix, methods, len(methods) > 0
}

func hasOptPolicy(p *analysis.Pass, args []ast.Expr, allowSPI bool) bool {
	for _, arg := range args {
		for opt, fn := range calls(p, arg) {
			switch {
			case isPkg(fn, httpxPkg, true) && (fn.Name() == "Public" || fn.Name() == "RequireAuth"):
				return true
			case isPkg(fn, httpxPkg, true) && fn.Name() == "RequirePerm":
				if len(opt.Args) > 0 && !slices.ContainsFunc(opt.Args, func(a ast.Expr) bool {
					return isBlankConst(p, a) || textConst(p, a) == "" && p.TypesInfo.Types[a].Value != nil
				}) {
					return true
				}
			case allowSPI && isPkg(fn, spiPkg, true) && (fn.Name() == "WithAuthPolicy" || fn.Name() == "WithMessageAuth"):
				if len(opt.Args) == 0 || policy(p, opt.Args[0]) {
					return true
				}
			}
		}
	}
	return false
}

func runGGO010(p *analysis.Pass) (any, error) {
	secured := map[types.Object]map[string]bool{}
	visitProd(p, "GGO010", []ast.Node{(*ast.AssignStmt)(nil), (*ast.CallExpr)(nil)}, func(n ast.Node, _ map[int]bool) {
		if a, ok := n.(*ast.AssignStmt); ok {
			id, ok := a.Lhs[0].(*ast.Ident)
			if !ok {
				return
			}
			obj := p.TypesInfo.ObjectOf(id)
			if obj == nil || !isNamed(obj.Type(), connectTransport, "Adapter") {
				return
			}
			m := map[string]bool{}
			for opt, f := range calls(p, a.Rhs[0]) {
				if isPkg(f, connectTransport, true) && f.Name() == "WithProcedurePolicy" && len(opt.Args) == 2 && policy(p, opt.Args[1]) {
					m[textConst(p, opt.Args[0])] = true
				}
			}
			secured[obj] = m
			return
		}
		c := n.(*ast.CallExpr)
		f, sel := funcObj(p, c)
		if isPkg(f, grpcTransport, true) && f.Name() == "New" {
			grpcPolicies(p, c)
			return
		}
		switch {
		case isPkg(f, connectTransport, false) && f.Name() == "Mount" && len(c.Args) >= 3:
			if hasOptPolicy(p, c.Args[3:], false) {
				return
			}
			if id, ok := sel.X.(*ast.Ident); ok {
				pols := secured[p.TypesInfo.ObjectOf(id)]
				prefix := textConst(p, c.Args[1])
				scope, _ := enclosingScope(p, c.Pos()).(*ast.BlockStmt)
				hPrefix, methods, verified := connectHandlerInfo(p, c.Args[2], scope)
				if prefix == "" {
					prefix = hPrefix
				}
				if verified && len(pols) > 0 {
					allCovered := true
					for _, m := range methods {
						found := prefix != "" && pols[prefix+m]
						if !found && prefix == "" {
							for k := range pols {
								found = found || strings.HasSuffix(k, "/"+m)
							}
						}
						allCovered = allCovered && found
					}
					if allCovered {
						return
					}
				}
			}
		case f != nil && f.Name() == "Subscribe" && len(c.Args) >= 3:
			if f.Signature().Params().Len() < 3 {
				return
			}
			sig, ok := f.Signature().Params().At(2).Type().Underlying().(*types.Signature)
			if !ok || sig.Params().Len() != 2 || !isNamed(sig.Params().At(1).Type(), spiPkg, "Message") {
				return
			}
			if hasOptPolicy(p, c.Args[3:], true) {
				return
			}
		default:
			return
		}
		p.Reportf(c.Pos(), "missing explicit auth policy for %s", f.Name())
	})
	return nil, nil
}

func outbound(f *types.Func) bool {
	name, sig := f.Name(), f.Signature()
	switch f.Pkg().Path() {
	case "net/http":
		return (sig.Recv() == nil || isNamed(sig.Recv().Type(), "net/http", "Client")) && slices.Contains([]string{"Do", "Get", "Post", "PostForm", "Head"}, name)
	case "net":
		return strings.HasPrefix(name, "Dial")
	case moduleRoot + "kit/client":
		return name == "RoundTrip" || name == "Do"
	case "google.golang.org/grpc":
		return name == "Invoke" || name == "NewStream"
	case "connectrpc.com/connect":
		return strings.HasPrefix(name, "Call")
	}
	if sig.Recv() == nil {
		return false
	}
	if sig.Params().Len() > 1 && isNamed(sig.Params().At(1).Type(), "connectrpc.com/connect", "Request") {
		return true
	}
	if r := sig.Recv().Type(); r != nil {
		if p, ok := types.Unalias(r).(*types.Pointer); ok {
			r = p.Elem()
		}
		if n, ok := types.Unalias(r).(*types.Named); ok && strings.HasSuffix(n.Obj().Name(), "Client") && sig.Variadic() && sig.Params().Len() >= 2 && isNamed(sig.Params().At(0).Type(), "context", "Context") {
			if sl, ok := sig.Params().At(sig.Params().Len() - 1).Type().(*types.Slice); ok {
				return isNamed(sl.Elem(), "google.golang.org/grpc", "CallOption")
			}
		}
	}
	return false
}

func reachesOutbound(p *analysis.Pass, root ast.Node, depth int, seen map[types.Object]bool) bool {
	for _, f := range calls(p, root) {
		if outbound(f) {
			return true
		}
		if depth > 0 && !seen[f] {
			seen[f] = true
			if body := localBody(p, f); body != nil && reachesOutbound(p, body, depth-1, seen) {
				return true
			}
		}
	}
	return false
}

func runGGO011(p *analysis.Pass) (any, error) {
	visitProd(p, "GGO011", []ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node, m map[int]bool) {
		c := n.(*ast.CallExpr)
		f, _ := funcObj(p, c)
		if f == nil || f.Name() != "WithinTx" || len(c.Args) < 2 || f.Signature().Params().Len() < 2 || !isNamed(f.Signature().Params().At(0).Type(), "context", "Context") {
			return
		}
		sig, callback := f.Signature().Params().At(1).Type().Underlying().(*types.Signature)
		if !callback || sig.Params().Len() != 1 || !isNamed(sig.Params().At(0).Type(), "context", "Context") ||
			sig.Results().Len() != 1 || !types.Identical(sig.Results().At(0).Type(), errorType) {
			return
		}
		body := resolveFuncBody(p, c.Args[1])
		if body == nil {
			return
		}
		if _, isLit := ast.Unparen(c.Args[1]).(*ast.FuncLit); !isLit {
			if reachesOutbound(p, body, 4, map[types.Object]bool{}) && !isAllowed(p, m, c) {
				p.Reportf(c.Args[1].Pos(), "outbound call inside WithinTx")
			}
			return
		}
		for call, callee := range calls(p, body) {
			found := outbound(callee)
			if !found {
				if sub := localBody(p, callee); sub != nil {
					found = reachesOutbound(p, sub, 3, map[types.Object]bool{callee: true})
				}
			}
			if found && !isAllowed(p, m, call) {
				p.Reportf(call.Pos(), "outbound %s inside WithinTx", callee.Name())
			}
		}
	})
	return nil, nil
}

var writeSQL = regexp.MustCompile(`(?i)^\s*(INSERT|UPDATE|DELETE)\b`)

func runGGO012(p *analysis.Pass) (any, error) {
	if strings.HasPrefix(p.Pkg.Path()+"/", moduleRoot+"kit/outbox/") {
		return nil, nil
	}
	visitProd(p, "GGO012", []ast.Node{(*ast.FuncDecl)(nil)}, func(n ast.Node, m map[int]bool) {
		var pubs []*ast.CallExpr
		write := false
		for c, f := range calls(p, n) {
			sig := f.Signature()
			if sig.Recv() == nil || isAllowed(p, m, c) {
				continue
			}
			switch f.Name() {
			case "Exec", "ExecContext", "QueryRowContext":
				i := 0
				if sig.Params().Len() > 0 && isNamed(sig.Params().At(0).Type(), "context", "Context") {
					i = 1
				}
				write = write || i < len(c.Args) && writeSQL.MatchString(textConst(p, c.Args[i]))
			case "Create", "Save", "Update", "Delete":
				recv := strings.ToLower(types.TypeString(sig.Recv().Type(), nil))
				write = write || strings.HasSuffix(recv, "repo") || strings.HasSuffix(recv, "repository")
			case "Publish":
				if sig.Params().Len() == 2 && isNamed(sig.Params().At(1).Type(), spiPkg, "Message") {
					pubs = append(pubs, c)
				}
			case "Enqueue":
				if isPkg(f, moduleRoot+"kit/outbox", false) {
					return
				}
			}
		}
		if write {
			for _, c := range pubs {
				p.Reportf(c.Pos(), "DB and Publish dual-write without outbox")
			}
		}
	})
	return nil, nil
}

func invokesRecoverDirectly(p *analysis.Pass, body *ast.BlockStmt) bool {
	found := false
	ast.Inspect(body, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit, *ast.DeferStmt:
			return false
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok && p.TypesInfo.ObjectOf(id) == types.Universe.Lookup("recover") {
				found = true
			}
		}
		return !found
	})
	return found
}

func isPooledHttpxCtx(p *analysis.Pass, e ast.Expr) bool {
	if t := p.TypesInfo.TypeOf(e); t != nil {
		_, isPtr := types.Unalias(t).(*types.Pointer)
		return isPtr && isNamed(t, httpxPkg, "Context")
	}
	return false
}

func tracked(p *analysis.Pass, root, node ast.Node, body *ast.BlockStmt) bool {
	fd := root.(*ast.FuncDecl)
	if fd.Recv != nil && (fd.Name.Name == "Serve" || fd.Name.Name == "Drain") {
		recv := p.TypesInfo.TypeOf(fd.Recv.List[0].Type)
		for _, pkg := range p.Pkg.Imports() {
			if recv != nil && pkg.Path() == corePkg+"/host" && pkg.Scope().Lookup("Transport") != nil && types.AssignableTo(recv, pkg.Scope().Lookup("Transport").Type()) {
				return true
			}
		}
	}
	if body == nil {
		return false
	}
	protected := false
	ast.Inspect(body, func(n ast.Node) bool {
		if d, ok := n.(*ast.DeferStmt); ok && d.Call != nil {
			if db := resolveFuncBody(p, d.Call.Fun); db != nil && invokesRecoverDirectly(p, db) {
				protected = true
			}
		}
		_, nested := n.(*ast.FuncLit)
		return !nested && !protected
	})
	if protected {
		return true
	}
	for c, f := range calls(p, body) {
		if isPkg(f, "sync", false) && f.Name() == "Wait" && len(body.List) == 2 && mentionsObj(p, body.List[1], types.Universe.Lookup("close")) {
			return true
		}
		if !isPkg(f, "sync", false) || f.Name() != "Done" {
			continue
		}
		_, sel := funcObj(p, c)
		for add, fn := range calls(p, root) {
			_, target := funcObj(p, add)
			if fn.Name() == "Add" && isPkg(fn, "sync", false) && add.Pos() < node.Pos() && target != nil && sel != nil && exprText(target.X) == exprText(sel.X) {
				return true
			}
		}
	}
	return false
}

func runGGO013(p *analysis.Pass) (any, error) {
	visitProd(p, "GGO013", []ast.Node{(*ast.FuncDecl)(nil)}, func(root ast.Node, m map[int]bool) {
		fd := root.(*ast.FuncDecl)
		if fd.Body == nil {
			return
		}
		for n := range ast.Preorder(fd.Body) {
			if isAllowed(p, m, n) {
				continue
			}
			var lit *ast.FuncLit
			var body *ast.BlockStmt
			var args []ast.Expr
			goStmt := false
			switch s := n.(type) {
			case *ast.GoStmt:
				goStmt = true
				lit, _ = s.Call.Fun.(*ast.FuncLit)
				body = resolveFuncBody(p, s.Call.Fun)
				args = s.Call.Args
			case *ast.CallExpr:
				f, _ := funcObj(p, s)
				if (isPkg(f, "sync", false) || isPkg(f, "golang.org/x/sync/errgroup", false)) && f.Name() == "Go" && len(s.Args) > 0 {
					lit, _ = s.Args[0].(*ast.FuncLit)
				} else {
					continue
				}
			default:
				continue
			}
			captured := slices.ContainsFunc(args, func(a ast.Expr) bool { return isPooledHttpxCtx(p, a) })
			if lit != nil {
				for x := range ast.Preorder(lit.Body) {
					if captured {
						break
					}
					id, _ := x.(*ast.Ident)
					if v, ok := p.TypesInfo.Uses[id].(*types.Var); ok && !v.IsField() && v.Pos() < lit.Pos() && isNamed(v.Type(), httpxPkg, "Context") {
						_, captured = types.Unalias(v.Type()).(*types.Pointer)
					}
				}
			}
			if captured {
				p.Reportf(n.Pos(), "goroutine captures pooled *httpx.Context")
			} else if goStmt && !(p.Pkg.Name() == "main" && fd.Name.Name == "main") && !tracked(p, root, n, body) {
				p.Reportf(n.Pos(), "untracked goroutine without ownership or deferred recover")
			}
		}
	})
	return nil, nil
}

var highCardAttrKeys = []string{"user_id", "order_id", "request_id", "trace_id", "span_id", "ip", "email", "token", "user.id", "client.address", "enduser.id", "session.id", "url.full"}

func runGGO014(p *analysis.Pass) (any, error) {
	seen := map[*ast.CallExpr]bool{}
	visitProd(p, "GGO014", []ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node, m map[int]bool) {
		f, _ := funcObj(p, n.(*ast.CallExpr))
		if !isPkg(f, "go.opentelemetry.io/otel/metric", false) || !slices.Contains([]string{"Add", "Record", "WithAttributes", "WithAttributeSet"}, f.Name()) {
			return
		}
		for c, attr := range calls(p, n) {
			if seen[c] || isAllowed(p, m, c) || attr.Pkg() == nil || attr.Pkg().Path() != "go.opentelemetry.io/otel/attribute" {
				continue
			}
			var keyExpr, valExpr ast.Expr
			if isPkg(attr, "go.opentelemetry.io/otel/attribute", true) && slices.Contains([]string{"String", "Int", "Int64", "Float64", "Bool"}, attr.Name()) && len(c.Args) == 2 {
				keyExpr, valExpr = c.Args[0], c.Args[1]
			} else if _, fsel := funcObj(p, c); fsel != nil && attr.Signature().Recv() != nil && isNamed(attr.Signature().Recv().Type(), "go.opentelemetry.io/otel/attribute", "Key") && len(c.Args) == 1 {
				if kc, ok := ast.Unparen(fsel.X).(*ast.CallExpr); ok && len(kc.Args) == 1 {
					keyExpr = kc.Args[0]
				}
				valExpr = c.Args[0]
			} else {
				continue
			}
			seen[c] = true
			key := strings.ToLower(textConst(p, keyExpr))
			if slices.Contains(highCardAttrKeys, key) || (valExpr != nil && isHighCardinalityExpr(p, valExpr)) {
				p.Reportf(c.Pos(), "high-cardinality OTel metric attribute %q", key)
			}
		}
	})
	return nil, nil
}
