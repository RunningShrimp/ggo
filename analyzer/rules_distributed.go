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
			var body ast.Node = opt.Args[0]
			if id, ok := body.(*ast.Ident); ok {
				if block := localBody(p, p.TypesInfo.ObjectOf(id)); block != nil {
					body = block
				} else {
					p.Reportf(c.Pos(), "cannot verify gRPC auth policy for dynamic registration")
				}
			}
			regs = append(regs, body)
		}
	}
	for _, body := range regs {
		for call, f := range calls(p, body) {
			service := strings.TrimSuffix(strings.TrimPrefix(f.Name(), "Register"), "Server")
			if len(call.Args) != 2 || f.Signature().Params().Len() != 2 || f.Name() != "Register"+service+"Server" ||
				isPkg(f, "google.golang.org/grpc/health/grpc_health_v1", true) || isPkg(f, "google.golang.org/grpc/reflection", true) {
				continue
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
		}
	}
}

func runGGO010(p *analysis.Pass) (any, error) {
	secured := map[types.Object][]string{}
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
			delete(secured, obj)
			for opt, f := range calls(p, a.Rhs[0]) {
				if isPkg(f, connectTransport, true) && f.Name() == "WithProcedurePolicy" && len(opt.Args) == 2 && policy(p, opt.Args[1]) {
					secured[obj] = append(secured[obj], textConst(p, opt.Args[0]))
				}
			}
			return
		}
		c := n.(*ast.CallExpr)
		f, sel := funcObj(p, c)
		if isPkg(f, grpcTransport, true) && f.Name() == "New" {
			grpcPolicies(p, c)
			return
		}
		switch {
		case isPkg(f, connectTransport, false) && f.Name() == "Mount" && len(c.Args) >= 2:
			if id, ok := sel.X.(*ast.Ident); ok {
				prefix := textConst(p, c.Args[1])
				if prefix != "" && slices.ContainsFunc(secured[p.TypesInfo.ObjectOf(id)], func(s string) bool { return strings.HasPrefix(s, prefix) }) {
					return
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
		default:
			return
		}
		for opt, fn := range calls(p, c) {
			switch fn.Name() {
			case "WithAuthPolicy", "WithMessageAuth", "Public", "RequireAuth":
				return
			case "RequirePerm":
				if len(opt.Args) > 0 && strings.TrimSpace(textConst(p, opt.Args[0])) != "" {
					return
				}
			}
		}
		p.Reportf(c.Pos(), "missing explicit auth policy for %s", f.Name())
	})
	return nil, nil
}

func outbound(f *types.Func) bool {
	name, sig := f.Name(), f.Signature()
	switch f.Pkg().Path() {
	case "net/http":
		return (sig.Recv() == nil || isNamed(sig.Recv().Type(), "net/http", "Client")) && slices.Contains([]string{"Do", "Get", "Post", "Head"}, name)
	case moduleRoot + "kit/client":
		return name == "RoundTrip" || name == "Do"
	case "google.golang.org/grpc":
		return name == "Invoke" || name == "NewStream"
	case "connectrpc.com/connect":
		return strings.HasPrefix(name, "Call")
	}
	return sig.Recv() != nil && sig.Params().Len() > 1 && isNamed(sig.Params().At(1).Type(), "connectrpc.com/connect", "Request")
}

func runGGO011(p *analysis.Pass) (any, error) {
	visitProd(p, "GGO011", []ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node, m map[int]bool) {
		c := n.(*ast.CallExpr)
		f, _ := funcObj(p, c)
		if f == nil || f.Name() != "WithinTx" || len(c.Args) < 2 || f.Signature().Params().Len() < 2 || !isNamed(f.Signature().Params().At(0).Type(), "context", "Context") {
			return
		}
		sig, callback := f.Signature().Params().At(1).Type().Underlying().(*types.Signature)
		lit, ok := c.Args[1].(*ast.FuncLit)
		if !ok || !callback || sig.Params().Len() != 1 || !isNamed(sig.Params().At(0).Type(), "context", "Context") ||
			sig.Results().Len() != 1 || !types.Identical(sig.Results().At(0).Type(), errorType) {
			return
		}
		for call, callee := range calls(p, lit) {
			found := outbound(callee)
			if body := localBody(p, callee); body != nil {
				for _, sub := range calls(p, body) {
					if outbound(sub) {
						found = true
						break
					}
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

func tracked(p *analysis.Pass, root ast.Node, lit *ast.FuncLit) bool {
	fd := root.(*ast.FuncDecl)
	if fd.Recv != nil && (fd.Name.Name == "Serve" || fd.Name.Name == "Drain") {
		recv := p.TypesInfo.TypeOf(fd.Recv.List[0].Type)
		for _, pkg := range p.Pkg.Imports() {
			if recv != nil && pkg.Path() == corePkg+"/host" && pkg.Scope().Lookup("Transport") != nil && types.AssignableTo(recv, pkg.Scope().Lookup("Transport").Type()) {
				return true
			}
		}
	}
	protected := false
	ast.Inspect(lit.Body, func(n ast.Node) bool {
		if d, ok := n.(*ast.DeferStmt); ok && mentionsObj(p, d.Call, types.Universe.Lookup("recover")) {
			protected = true
		}
		_, nested := n.(*ast.FuncLit)
		return !nested && !protected
	})
	if protected {
		return true
	}
	for c, f := range calls(p, lit.Body) {
		if isPkg(f, "sync", false) && f.Name() == "Wait" && len(lit.Body.List) == 2 && mentionsObj(p, lit.Body.List[1], types.Universe.Lookup("close")) {
			return true
		}
		if !isPkg(f, "sync", false) || f.Name() != "Done" {
			continue
		}
		_, sel := funcObj(p, c)
		for add, fn := range calls(p, root) {
			_, target := funcObj(p, add)
			if fn.Name() == "Add" && isPkg(fn, "sync", false) && add.Pos() < lit.Pos() && target != nil && sel != nil && exprText(target.X) == exprText(sel.X) {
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
			var lit *ast.FuncLit
			switch s := n.(type) {
			case *ast.GoStmt:
				lit, _ = s.Call.Fun.(*ast.FuncLit)
			case *ast.CallExpr:
				f, _ := funcObj(p, s)
				if (isPkg(f, "sync", false) || isPkg(f, "golang.org/x/sync/errgroup", false)) && f.Name() == "Go" && len(s.Args) > 0 {
					lit, _ = s.Args[0].(*ast.FuncLit)
				}
			}
			if lit == nil || isAllowed(p, m, n) {
				continue
			}
			captured := false
			for x := range ast.Preorder(lit.Body) {
				id, _ := x.(*ast.Ident)
				v, ok := p.TypesInfo.Uses[id].(*types.Var)
				if ok && !v.IsField() && v.Pos() < lit.Pos() && isNamed(v.Type(), httpxPkg, "Context") {
					_, captured = types.Unalias(v.Type()).(*types.Pointer)
					if captured {
						break
					}
				}
			}
			if captured {
				p.Reportf(n.Pos(), "goroutine captures pooled *httpx.Context")
			} else if _, goStmt := n.(*ast.GoStmt); goStmt && !(p.Pkg.Name() == "main" && fd.Name.Name == "main") && !tracked(p, root, lit) {
				p.Reportf(n.Pos(), "untracked goroutine without ownership or deferred recover")
			}
		}
	})
	return nil, nil
}

func runGGO014(p *analysis.Pass) (any, error) {
	seen := map[*ast.CallExpr]bool{}
	visitProd(p, "GGO014", []ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node, m map[int]bool) {
		f, _ := funcObj(p, n.(*ast.CallExpr))
		if !isPkg(f, "go.opentelemetry.io/otel/metric", false) || !slices.Contains([]string{"Add", "Record", "WithAttributes"}, f.Name()) {
			return
		}
		for c, attr := range calls(p, n) {
			if !isPkg(attr, "go.opentelemetry.io/otel/attribute", true) ||
				!slices.Contains([]string{"String", "Int", "Int64", "Float64"}, attr.Name()) || len(c.Args) != 2 || seen[c] || isAllowed(p, m, c) {
				continue
			}
			seen[c] = true
			key := strings.ToLower(textConst(p, c.Args[0]))
			if slices.Contains([]string{"user_id", "order_id", "request_id", "trace_id", "span_id", "ip", "email", "token"}, key) || isHighCardinalityExpr(p, c.Args[1]) {
				p.Reportf(c.Pos(), "high-cardinality OTel metric attribute %q", key)
			}
		}
	})
	return nil, nil
}
