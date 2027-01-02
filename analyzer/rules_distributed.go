package analyzer

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"iter"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
)

const (
	moduleRoot       = "github.com/RunningShrimp/ggo/"
	grpcTransport    = moduleRoot + "contrib/transport/grpc"
	connectTransport = moduleRoot + "contrib/transport/connect"
	otelAttrPkg      = "go.opentelemetry.io/otel/attribute"
	otelMetricPkg    = "go.opentelemetry.io/otel/metric"
	otelSemconvPref  = "go.opentelemetry.io/otel/semconv/"
	connectRPCPkg    = "connectrpc.com/connect"
)

func calls(p *analysis.Pass, root ast.Node) iter.Seq2[*ast.CallExpr, *types.Func] {
	return func(yield func(*ast.CallExpr, *types.Func) bool) {
		for n := range ast.Preorder(root) {
			c, ok := n.(*ast.CallExpr)
			if !ok {
				continue
			}
			for _, t := range funcTargets(p, c) {
				if t.fn.Pkg() != nil && !yield(c, t.fn) {
					return
				}
			}
		}
	}
}

func localBody(p *analysis.Pass, obj types.Object) *ast.BlockStmt {
	if fn, ok := obj.(*types.Func); ok && fn == nil {
		return nil
	}
	if obj == nil || obj.Pkg() != p.Pkg || fileOf(p, obj.Pos()) == nil {
		return nil
	}
	for _, d := range fileOf(p, obj.Pos()).Decls {
		if f, ok := d.(*ast.FuncDecl); ok && f.Name.Pos() == obj.Pos() {
			return f.Body
		}
	}
	return nil
}

func resolveFuncBodies(p *analysis.Pass, e ast.Expr, seen map[*types.Var]bool) []*ast.BlockStmt {
	switch v := ast.Unparen(e).(type) {
	case *ast.FuncLit:
		return []*ast.BlockStmt{v.Body}
	case *ast.Ident:
		obj := p.TypesInfo.ObjectOf(v)
		if fn, ok := obj.(*types.Func); ok {
			if b := localBody(p, fn); b != nil {
				return []*ast.BlockStmt{b}
			}
			return nil
		}
		vr, ok := obj.(*types.Var)
		if !ok || seen[vr] {
			return nil
		}
		seen[vr] = true
		rhs, _ := resolveVarExprs(p, vr)
		if len(rhs) == 0 {
			return nil
		}
		var out []*ast.BlockStmt
		for _, r := range rhs {
			bs := resolveFuncBodies(p, r, seen)
			if len(bs) == 0 {
				return nil
			}
			out = append(out, bs...)
		}
		return out
	case *ast.SelectorExpr:
		if b := localBody(p, p.TypesInfo.ObjectOf(v.Sel)); b != nil {
			return []*ast.BlockStmt{b}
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

func isRegisterServiceCall(f *types.Func) bool {
	return isPkg(f, "google.golang.org/grpc", false) && f.Name() == "RegisterService" &&
		f.Signature().Recv() != nil && isNamed(f.Signature().Recv().Type(), "google.golang.org/grpc", "Server")
}

func isRegisterServerCall(f *types.Func) (string, bool) {
	sig := f.Signature()
	svc := strings.TrimSuffix(strings.TrimPrefix(f.Name(), "Register"), "Server")
	ok := f.Pkg() != nil && sig.Recv() == nil && sig.Params().Len() == 2 &&
		svc != "" && f.Name() == "Register"+svc+"Server" &&
		isNamed(sig.Params().At(0).Type(), "google.golang.org/grpc", "Server")
	return svc, ok
}

func isExemptGRPCReg(f *types.Func) bool {
	return isPkg(f, "google.golang.org/grpc/health/grpc_health_v1", true) ||
		isPkg(f, "google.golang.org/grpc/reflection", true)
}

func descEntryNames(p *analysis.Pass, listExpr ast.Expr, field string) ([]string, bool) {
	listExpr = ast.Unparen(listExpr)
	if id, ok := listExpr.(*ast.Ident); ok && id.Name == "nil" {
		return nil, true
	}
	cl, ok := listExpr.(*ast.CompositeLit)
	if !ok {
		return nil, false
	}
	names := make([]string, 0, len(cl.Elts))
	for _, el := range cl.Elts {
		ec, ok := ast.Unparen(el).(*ast.CompositeLit)
		if !ok {
			return nil, false
		}
		name := ""
		for _, fe := range ec.Elts {
			kv, ok := fe.(*ast.KeyValueExpr)
			if !ok {
				return nil, false
			}
			if exprText(kv.Key) == field {
				name = strings.TrimSpace(textConst(p, kv.Value))
			}
		}
		if name == "" {
			return nil, false
		}
		names = append(names, name)
	}
	return names, true
}

func isVarFieldMutated(p *analysis.Pass, vr *types.Var) bool {
	fd := enclosingFuncDecl(p, vr.Pos())
	if fd == nil || fd.Body == nil {
		return false
	}
	mutated := false
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if as, ok := n.(*ast.AssignStmt); ok {
			mutated = slices.ContainsFunc(as.Lhs, func(lhs ast.Expr) bool {
				sel, ok := ast.Unparen(lhs).(*ast.SelectorExpr)
				return ok && isIdentObj(p.TypesInfo, sel.X, vr)
			})
		}
		return !mutated
	})
	return mutated
}

func resolveServiceDescMethods(
	p *analysis.Pass, e ast.Expr, seenVar map[*types.Var]bool, seenFn map[*types.Func]bool,
) ([]string, bool) {
	e = ast.Unparen(e)
	if u, ok := e.(*ast.UnaryExpr); ok && u.Op == token.AND {
		e = ast.Unparen(u.X)
	}
	switch v := e.(type) {
	case *ast.CompositeLit:
		if !isExactNamed(p.TypesInfo.TypeOf(v), "google.golang.org/grpc", "ServiceDesc") {
			return nil, false
		}
		var svc string
		var methods, streams []string
		for _, el := range v.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok {
				return nil, false
			}
			switch exprText(kv.Key) {
			case "ServiceName":
				svc = strings.TrimSpace(textConst(p, kv.Value))
			case "Methods":
				if methods, ok = descEntryNames(p, kv.Value, "MethodName"); !ok {
					return nil, false
				}
			case "Streams":
				if streams, ok = descEntryNames(p, kv.Value, "StreamName"); !ok {
					return nil, false
				}
			}
		}
		if svc == "" {
			return nil, false
		}
		paths := make([]string, 0, len(methods)+len(streams))
		for _, m := range append(methods, streams...) {
			paths = append(paths, "/"+svc+"/"+m)
		}
		return paths, true
	case *ast.Ident:
		vr, ok := p.TypesInfo.ObjectOf(v).(*types.Var)
		if !ok || seenVar[vr] || isVarFieldMutated(p, vr) {
			return nil, false
		}
		seenVar[vr] = true
		rhs, ow := resolveVarExprs(p, vr)
		if len(rhs) != 1 || ow != 1 {
			return nil, false
		}
		return resolveServiceDescMethods(p, rhs[0], seenVar, seenFn)
	case *ast.CallExpr:
		fn, _ := funcObj(p, v)
		body := localBody(p, fn)
		if body == nil || seenFn[fn] {
			return nil, false
		}
		seenFn[fn] = true
		var paths []string
		returns, ok := 0, true
		ast.Inspect(body, func(n ast.Node) bool {
			if _, isLit := n.(*ast.FuncLit); isLit {
				return false
			}
			ret, isRet := n.(*ast.ReturnStmt)
			if !isRet {
				return true
			}
			returns++
			var ps []string
			if len(ret.Results) != 1 {
				ok = false
			} else if ps, ok = resolveServiceDescMethods(p, ret.Results[0], seenVar, seenFn); ok {
				paths = append(paths, ps...)
			}
			return ok
		})
		return paths, ok && returns > 0
	}
	return nil, false
}

func grpcPolicies(p *analysis.Pass, c *ast.CallExpr, covered map[*ast.CallExpr]bool) {
	allowed := map[string]bool{}
	var regs []*ast.BlockStmt
	for _, arg := range c.Args {
		opt, ok := ast.Unparen(arg).(*ast.CallExpr)
		var f *types.Func
		if ok {
			f, _ = funcObj(p, opt)
		}
		if !ok || !isPkg(f, grpcTransport, true) {
			p.Reportf(arg.Pos(), "cannot verify gRPC auth policy for non-inline option %s", exprText(arg))
			continue
		}
		if f.Name() == "WithMethodPolicy" && len(opt.Args) == 2 {
			allowed[textConst(p, opt.Args[0])] = policy(p, opt.Args[1])
		} else if f.Name() == "WithRegister" && len(opt.Args) > 0 {
			if bs := resolveFuncBodies(p, opt.Args[0], map[*types.Var]bool{}); len(bs) == 0 {
				p.Reportf(c.Pos(), "cannot verify gRPC auth policy for dynamic registration")
			} else {
				regs = append(regs, bs...)
			}
		}
	}
	checkReg := func(call *ast.CallExpr, f *types.Func) bool {
		if isRegisterServiceCall(f) {
			covered[call] = true
			if len(call.Args) >= 1 {
				if paths, ok := resolveServiceDescMethods(p, call.Args[0], map[*types.Var]bool{}, map[*types.Func]bool{}); ok {
					for _, path := range paths {
						if !allowed[path] {
							p.Reportf(c.Pos(), "missing gRPC auth policy for %s", path)
						}
					}
					return true
				}
			}
			p.Reportf(c.Pos(), "cannot verify gRPC auth policy for RegisterService")
			return true
		}
		service, ok := isRegisterServerCall(f)
		if !ok || len(call.Args) != 2 {
			return false
		}
		covered[call] = true
		if isExemptGRPCReg(f) {
			return true
		}
		methods := types.NewMethodSet(f.Signature().Params().At(1).Type())
		if actual := p.TypesInfo.TypeOf(call.Args[1]); methods.Len() == 0 && actual != nil {
			methods = types.NewMethodSet(actual)
		}
		for i := range methods.Len() {
			m := methods.At(i).Obj().Name()
			if !ast.IsExported(m) {
				continue
			}
			path, suffix := "/"+service+"/"+m, "."+service+"/"+m
			ok := allowed[path]
			if v, yes := f.Pkg().Scope().Lookup(service + "_" + m + "_FullMethodName").(*types.Const); yes {
				path = constant.StringVal(v.Val())
				ok = allowed[path]
			} else {
				for k, valid := range allowed {
					ok = ok || (valid && strings.HasSuffix(k, suffix))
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
			if !checkReg(call, f) && depth > 0 && !seen[f] {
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

func connectHandlerInfo(p *analysis.Pass, e ast.Expr) (prefix string, methods []string, ok bool) {
	var call *ast.CallExpr
	switch v := ast.Unparen(e).(type) {
	case *ast.CallExpr:
		call = v
	case *ast.Ident:
		obj := p.TypesInfo.ObjectOf(v)
		if scope := enclosingFuncDecl(p, v.Pos()); scope != nil && scope.Body != nil && obj != nil {
			ast.Inspect(scope.Body, func(n ast.Node) bool {
				if as, isAs := n.(*ast.AssignStmt); isAs && len(as.Rhs) == 1 {
					if rc, isCall := ast.Unparen(as.Rhs[0]).(*ast.CallExpr); isCall {
						for _, lhs := range as.Lhs {
							if id, isID := ast.Unparen(lhs).(*ast.Ident); isID && p.TypesInfo.ObjectOf(id) == obj {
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

func bodyChecksAuth(p *analysis.Pass, body *ast.BlockStmt, onlyClear bool) bool {
	for _, cf := range calls(p, body) {
		if isPkg(cf, corePkg+"/contract", true) && cf.Name() == "ClearPrincipal" {
			return true
		}
		if !onlyClear && (cf.Name() == "Authenticate" || cf.Name() == "Verify" || cf.Name() == "Authorize") {
			return true
		}
	}
	return false
}

func handlerChecksAuth(p *analysis.Pass, arg ast.Expr) bool {
	bodies := resolveFuncBodies(p, arg, map[*types.Var]bool{})
	return len(bodies) > 0 && !slices.ContainsFunc(bodies, func(b *ast.BlockStmt) bool {
		return !bodyChecksAuth(p, b, false)
	})
}

func hasInvokerMW(p *analysis.Pass, rhs ast.Expr) bool {
	for opt, f := range calls(p, rhs) {
		if f.Name() != "WithInvokerMiddleware" {
			continue
		}
		for _, arg := range opt.Args {
			if _, isLit := ast.Unparen(arg).(*ast.CompositeLit); p.TypesInfo.Types[arg].IsNil() || isLit {
				continue
			}
			bs := resolveFuncBodies(p, arg, map[*types.Var]bool{})
			if len(bs) == 0 || !slices.ContainsFunc(bs, func(b *ast.BlockStmt) bool { return !bodyChecksAuth(p, b, false) }) {
				return true
			}
		}
	}
	return false
}

func chainKey(key []types.Object) string {
	var sb strings.Builder
	for _, o := range key {
		fmt.Fprintf(&sb, "%p:", o)
	}
	return sb.String()
}

func runGGO010(p *analysis.Pass) (any, error) {
	secured, brokerSec := map[string]map[string]bool{}, map[string]bool{}
	coveredGRPC := map[*ast.CallExpr]bool{}
	recordAssign := func(lhs, rhs ast.Expr) {
		key := objChain(p, lhs)
		if len(key) == 0 {
			return
		}
		k, obj := chainKey(key), key[len(key)-1]
		if isNamed(obj.Type(), connectTransport, "Adapter") {
			m := map[string]bool{}
			for opt, f := range calls(p, rhs) {
				if isPkg(f, connectTransport, true) && f.Name() == "WithProcedurePolicy" &&
					len(opt.Args) == 2 && policy(p, opt.Args[1]) {
					m[textConst(p, opt.Args[0])] = true
				}
			}
			secured[k] = m
		}
		if rc, ok := ast.Unparen(rhs).(*ast.CallExpr); ok {
			if cf, _ := funcObj(p, rc); cf != nil && cf.Name() == "New" {
				brokerSec[k] = hasInvokerMW(p, rc)
			}
		}
	}
	nodes := []ast.Node{(*ast.AssignStmt)(nil), (*ast.ValueSpec)(nil), (*ast.CallExpr)(nil)}
	visitProd(p, "GGO010", nodes, func(n ast.Node, _ allowSet) {
		switch s := n.(type) {
		case *ast.AssignStmt:
			if len(s.Lhs) > 0 && len(s.Rhs) > 0 {
				recordAssign(s.Lhs[0], s.Rhs[0])
			}
			return
		case *ast.ValueSpec:
			if len(s.Names) > 0 && len(s.Values) > 0 {
				recordAssign(s.Names[0], s.Values[0])
			}
			return
		}
		c := n.(*ast.CallExpr)
		f, sel := funcObj(p, c)
		if isPkg(f, grpcTransport, true) && f.Name() == "New" {
			grpcPolicies(p, c, coveredGRPC)
			return
		}
		switch {
		case isPkg(f, connectTransport, false) && f.Name() == "Mount" && len(c.Args) >= 3:
			if sel == nil {
				break
			}
			pols := secured[chainKey(objChain(p, sel.X))]
			prefix, hPrefix, methods, verified := textConst(p, c.Args[1]), "", []string(nil), false
			hPrefix, methods, verified = connectHandlerInfo(p, c.Args[2])
			if prefix == "" {
				prefix = hPrefix
			}
			if verified && len(pols) > 0 && !slices.ContainsFunc(methods, func(m string) bool {
				if prefix != "" {
					return !pols[prefix+m]
				}
				for k := range pols {
					if strings.HasSuffix(k, "/"+m) {
						return false
					}
				}
				return true
			}) {
				return
			}
		case f != nil && (f.Name() == "Subscribe" || f.Name() == "SubscribeDelivery") && len(c.Args) >= 3:
			if f.Signature().Params().Len() < 3 {
				return
			}
			sig, ok := f.Signature().Params().At(2).Type().Underlying().(*types.Signature)
			wantType := "Message"
			if f.Name() == "SubscribeDelivery" {
				wantType = "Delivery"
			}
			if !ok || sig.Params().Len() != 2 || !isNamed(sig.Params().At(1).Type(), spiPkg, wantType) {
				return
			}
			if f.Name() == "SubscribeDelivery" && f.Pkg() == p.Pkg {
				if body := localBody(p, f); body != nil && bodyChecksAuth(p, body, true) {
					return
				}
			}
			if (sel != nil && brokerSec[chainKey(objChain(p, sel.X))]) || handlerChecksAuth(p, c.Args[2]) {
				return
			}
		default:
			return
		}
		p.Reportf(c.Pos(), "missing explicit auth policy for %s", f.Name())
	})
	visitProd(p, "GGO010", []ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node, _ allowSet) {
		c := n.(*ast.CallExpr)
		if coveredGRPC[c] {
			return
		}
		f, _ := funcObj(p, c)
		if f == nil {
			return
		}
		if isRegisterServiceCall(f) {
			p.Reportf(c.Pos(), "gRPC RegisterService called outside grpctransport.WithRegister (auth policy bypassed)")
			return
		}
		if _, ok := isRegisterServerCall(f); ok && !isExemptGRPCReg(f) {
			p.Reportf(c.Pos(), "gRPC %s called outside grpctransport.WithRegister (auth policy bypassed)", f.Name())
		}
	})
	return nil, nil
}

func outbound(f *types.Func) bool {
	name, sig := f.Name(), f.Signature()
	recv := sig.Recv()
	switch f.Pkg().Path() {
	case "net/http":
		if recv == nil || isNamed(recv.Type(), "net/http", "Client") {
			return slices.Contains([]string{"Do", "Get", "Post", "PostForm", "Head"}, name)
		}
		return name == "RoundTrip" &&
			(isNamed(recv.Type(), "net/http", "RoundTripper") || isNamed(recv.Type(), "net/http", "Transport"))
	case "net", "crypto/tls":
		return strings.HasPrefix(name, "Dial")
	case moduleRoot + "kit/client":
		return name == "RoundTrip" || name == "Do"
	case "google.golang.org/grpc":
		return name == "Invoke" || name == "NewStream"
	case connectRPCPkg:
		isStream := recv != nil && (isNamed(recv.Type(), connectRPCPkg, "ClientStreamForClient") ||
			isNamed(recv.Type(), connectRPCPkg, "BidiStreamForClient"))
		return strings.HasPrefix(name, "Call") || (isStream &&
			slices.Contains([]string{"Send", "Receive", "CloseAndReceive", "CloseRequest", "CloseResponse"}, name))
	}
	if recv == nil {
		return false
	}
	if sig.Params().Len() > 1 && isNamed(sig.Params().At(1).Type(), connectRPCPkg, "Request") {
		return true
	}
	if sig.Params().Len() == 1 && isNamed(sig.Params().At(0).Type(), "context", "Context") && sig.Results().Len() >= 1 {
		rt := sig.Results().At(0).Type()
		if isNamed(rt, connectRPCPkg, "ClientStreamForClient") || isNamed(rt, connectRPCPkg, "BidiStreamForClient") {
			return true
		}
	}
	r := types.Unalias(recv.Type())
	if ptr, ok := r.(*types.Pointer); ok {
		r = ptr.Elem()
	}
	n, ok := types.Unalias(r).(*types.Named)
	if ok && strings.HasSuffix(n.Obj().Name(), "Client") && sig.Variadic() &&
		sig.Params().Len() >= 2 && isNamed(sig.Params().At(0).Type(), "context", "Context") {
		if sl, ok := sig.Params().At(sig.Params().Len() - 1).Type().(*types.Slice); ok {
			return isNamed(sl.Elem(), "google.golang.org/grpc", "CallOption")
		}
	}
	return false
}

func reachesOutbound(p *analysis.Pass, root ast.Node, depth int, seen map[types.Object]int) bool {
	for _, f := range calls(p, root) {
		if outbound(f) {
			return true
		}
		if depth > 0 {
			if prev, ok := seen[f]; !ok || depth > prev {
				seen[f] = depth
				if body := localBody(p, f); body != nil && reachesOutbound(p, body, depth-1, seen) {
					return true
				}
			}
		}
	}
	return false
}

func isWithinTxCall(p *analysis.Pass, c *ast.CallExpr) bool {
	f, _ := funcObj(p, c)
	if f == nil || f.Name() != "WithinTx" || len(c.Args) < 2 || f.Signature().Params().Len() < 2 ||
		!isNamed(f.Signature().Params().At(0).Type(), "context", "Context") {
		return false
	}
	sig, ok := f.Signature().Params().At(1).Type().Underlying().(*types.Signature)
	return ok && sig.Params().Len() == 1 && isNamed(sig.Params().At(0).Type(), "context", "Context") &&
		sig.Results().Len() == 1 && types.Identical(sig.Results().At(0).Type(), errorType)
}

func runGGO011(p *analysis.Pass) (any, error) {
	visitProd(p, "GGO011", []ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node, m allowSet) {
		c := n.(*ast.CallExpr)
		if !isWithinTxCall(p, c) || p.TypesInfo.Types[c.Args[1]].IsNil() {
			return
		}
		bodies := resolveFuncBodies(p, c.Args[1], map[*types.Var]bool{})
		if len(bodies) == 0 {
			p.Reportf(c.Args[1].Pos(), "cannot verify WithinTx callback %s for outbound calls", exprText(c.Args[1]))
			return
		}
		if _, isLit := ast.Unparen(c.Args[1]).(*ast.FuncLit); !isLit {
			for _, body := range bodies {
				if reachesOutbound(p, body, 4, map[types.Object]int{}) {
					p.Reportf(c.Args[1].Pos(), "outbound call inside WithinTx")
					return
				}
			}
			return
		}
		for call, callee := range calls(p, bodies[0]) {
			found := outbound(callee)
			if !found {
				if sub := localBody(p, callee); sub != nil {
					found = reachesOutbound(p, sub, 3, map[types.Object]int{callee: 3})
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
	reported := map[*ast.CallExpr]bool{}
	visitProd(p, "GGO012", []ast.Node{(*ast.FuncDecl)(nil), (*ast.FuncLit)(nil)}, func(n ast.Node, m allowSet) {
		var body *ast.BlockStmt
		if fd, ok := n.(*ast.FuncDecl); ok {
			body = fd.Body
		} else {
			body = n.(*ast.FuncLit).Body
		}
		if body == nil {
			return
		}
		txCallbacks, write, enqueued := map[*ast.FuncLit]bool{}, false, false
		var pubs []*ast.CallExpr
		ast.Inspect(body, func(cur ast.Node) bool {
			if fl, ok := cur.(*ast.FuncLit); cur == nil || (ok && !txCallbacks[fl]) {
				return false
			}
			c, ok := cur.(*ast.CallExpr)
			if !ok {
				return true
			}
			if isWithinTxCall(p, c) {
				if fl, ok := ast.Unparen(c.Args[1]).(*ast.FuncLit); ok {
					txCallbacks[fl] = true
				}
			}
			if isAllowed(p, m, c) {
				return true
			}
			for _, t := range funcTargets(p, c) {
				sig := t.fn.Signature()
				if sig.Recv() == nil {
					continue
				}
				switch t.fn.Name() {
				case "Exec", "ExecContext", "QueryRowContext":
					i := 0
					if sig.Params().Len() > 0 && isNamed(sig.Params().At(0).Type(), "context", "Context") {
						i = 1
					}
					write = write || (i < len(c.Args) && writeSQL.MatchString(textConst(p, c.Args[i])))
				case "Create", "Save", "Update", "Delete":
					recv := strings.ToLower(types.TypeString(sig.Recv().Type(), nil))
					write = write || strings.HasSuffix(recv, "repo") || strings.HasSuffix(recv, "repository")
				case "Publish":
					if sig.Params().Len() == 2 && isNamed(sig.Params().At(1).Type(), spiPkg, "Message") {
						pubs = append(pubs, c)
					}
				case "Enqueue":
					enqueued = enqueued || isPkg(t.fn, moduleRoot+"kit/outbox", false)
				}
			}
			return true
		})
		for _, c := range pubs {
			if write && !enqueued && !reported[c] {
				reported[c] = true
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

func isRequestScopedType(t types.Type, seen map[types.Type]bool) bool {
	if t == nil {
		return false
	}
	if t = types.Unalias(t); seen[t] {
		return false
	}
	if isExactNamed(t, "net/http", "ResponseWriter") {
		return true
	}
	switch u := t.(type) {
	case *types.Pointer:
		return isExactNamed(u.Elem(), "net/http", "Request") || isRequestScopedType(u.Elem(), seen)
	case *types.Map:
		return isRequestScopedType(u.Key(), seen) || isRequestScopedType(u.Elem(), seen)
	case interface{ Elem() types.Type }:
		return isRequestScopedType(u.Elem(), seen)
	case *types.Named:
		seen[t] = true
		return isRequestScopedType(u.Underlying(), seen)
	case *types.Struct:
		seen[t] = true
		for i := range u.NumFields() {
			if isRequestScopedType(u.Field(i).Type(), seen) {
				return true
			}
		}
	}
	return false
}

func objChain(p *analysis.Pass, e ast.Expr) []types.Object {
	switch v := ast.Unparen(e).(type) {
	case *ast.Ident:
		if o := p.TypesInfo.ObjectOf(v); o != nil {
			return []types.Object{o}
		}
	case *ast.UnaryExpr:
		return objChain(p, v.X)
	case *ast.SelectorExpr:
		base := objChain(p, v.X)
		if sel := p.TypesInfo.ObjectOf(v.Sel); len(base) > 0 && sel != nil {
			return append(base, sel)
		}
	}
	return nil
}

func hasLeadingDefers(p *analysis.Pass, root, node ast.Node, body *ast.BlockStmt) bool {
	if body == nil || len(body.List) == 0 {
		return false
	}
	hasRecover, hasDone, doneMatched := false, false, false
	hasAnyAdd := false
	for add, fn := range calls(p, root) {
		if isPkg(fn, "sync", false) && fn.Name() == "Add" && add.Pos() < node.Pos() {
			if fn.Signature().Recv() != nil && isNamed(fn.Signature().Recv().Type(), "sync", "WaitGroup") {
				hasAnyAdd = true
				break
			}
		}
	}
	for _, st := range body.List {
		d, ok := st.(*ast.DeferStmt)
		if !ok || d.Call == nil {
			break
		}
		for _, db := range resolveFuncBodies(p, d.Call.Fun, map[*types.Var]bool{}) {
			if invokesRecoverDirectly(p, db) {
				hasRecover = true
			}
		}
		fn, sel := funcObj(p, d.Call)
		if isPkg(fn, "sync", false) && fn.Name() == "Done" && sel != nil &&
			fn.Signature().Recv() != nil && isNamed(fn.Signature().Recv().Type(), "sync", "WaitGroup") {
			hasDone = true
			doneChain := objChain(p, sel.X)
			if len(doneChain) > 0 {
				for add, afn := range calls(p, root) {
					if !isPkg(afn, "sync", false) || afn.Name() != "Add" || add.Pos() >= node.Pos() {
						continue
					}
					if _, asel := funcObj(p, add); asel != nil && slices.Equal(objChain(p, asel.X), doneChain) {
						doneMatched = true
						break
					}
				}
			}
		}
	}
	return hasRecover && (!hasDone || !hasAnyAdd || doneMatched)
}

func tracked(p *analysis.Pass, root, node ast.Node, body *ast.BlockStmt) bool {
	if fd, ok := root.(*ast.FuncDecl); ok && fd.Recv != nil && (fd.Name.Name == "Serve" || fd.Name.Name == "Drain") {
		recv := p.TypesInfo.TypeOf(fd.Recv.List[0].Type)
		for _, pkg := range p.Pkg.Imports() {
			if recv != nil && pkg.Path() == corePkg+"/host" && pkg.Scope().Lookup("Transport") != nil &&
				types.AssignableTo(recv, pkg.Scope().Lookup("Transport").Type()) {
				return true
			}
		}
	}
	if body == nil {
		return false
	}
	if len(body.List) == 2 {
		es0, ok0 := body.List[0].(*ast.ExprStmt)
		es1, ok1 := body.List[1].(*ast.ExprStmt)
		if ok0 && ok1 {
			c0, cOk0 := ast.Unparen(es0.X).(*ast.CallExpr)
			c1, cOk1 := ast.Unparen(es1.X).(*ast.CallExpr)
			if cOk0 && cOk1 {
				if f0, _ := funcObj(p, c0); isPkg(f0, "sync", false) && f0.Name() == "Wait" &&
					isIdentObj(p.TypesInfo, c1.Fun, types.Universe.Lookup("close")) {
					return true
				}
			}
		}
	}
	return hasLeadingDefers(p, root, node, body)
}

func capturesRequestScoped(p *analysis.Pass, body *ast.BlockStmt) bool {
	for x := range ast.Preorder(body) {
		id, ok := x.(*ast.Ident)
		if !ok {
			continue
		}
		if v, ok := p.TypesInfo.Uses[id].(*types.Var); ok && !v.IsField() &&
			v.Pos() < body.Pos() && isRequestScopedType(v.Type(), map[types.Type]bool{}) {
			return true
		}
	}
	return false
}

func checkSpawnNode(p *analysis.Pass, root ast.Node, isMain, inFuncLit bool, n ast.Node) {
	var fun ast.Expr
	var args []ast.Expr
	switch s := n.(type) {
	case *ast.GoStmt:
		fun, args = ast.Unparen(s.Call.Fun), s.Call.Args
	case *ast.CallExpr:
		f, _ := funcObj(p, s)
		if (isPkg(f, "sync", false) || isPkg(f, "golang.org/x/sync/errgroup", false)) &&
			f.Name() == "Go" && len(s.Args) > 0 {
			fun = ast.Unparen(s.Args[0])
			if fc, ok := fun.(*ast.CallExpr); ok {
				args = fc.Args
			}
		} else {
			return
		}
	default:
		return
	}
	bodies := resolveFuncBodies(p, fun, map[*types.Var]bool{})
	captured := slices.ContainsFunc(args, func(a ast.Expr) bool {
		return isRequestScopedType(p.TypesInfo.TypeOf(a), map[types.Type]bool{})
	})
	if !captured && len(bodies) > 0 {
		if _, ok := fun.(*ast.FuncLit); ok {
			captured = capturesRequestScoped(p, bodies[0])
		} else if id, ok := fun.(*ast.Ident); ok {
			if _, isVar := p.TypesInfo.ObjectOf(id).(*types.Var); isVar {
				captured = slices.ContainsFunc(bodies, func(b *ast.BlockStmt) bool { return capturesRequestScoped(p, b) })
			}
		}
	}
	if captured {
		p.Reportf(n.Pos(), "goroutine captures request-scoped http.ResponseWriter or *http.Request")
		return
	}
	if isMain && !inFuncLit {
		return
	}
	if len(bodies) == 0 || slices.ContainsFunc(bodies, func(b *ast.BlockStmt) bool {
		return !tracked(p, root, n, b)
	}) {
		p.Reportf(n.Pos(), "untracked goroutine without ownership or deferred recover")
	}
}

func runGGO013(p *analysis.Pass) (any, error) {
	visitProd(p, "GGO013", []ast.Node{(*ast.FuncDecl)(nil), (*ast.ValueSpec)(nil)}, func(root ast.Node, m allowSet) {
		isMain, walkRoot := false, root
		if r, ok := root.(*ast.FuncDecl); ok {
			if r.Body == nil {
				return
			}
			isMain, walkRoot = p.Pkg.Name() == "main" && r.Name.Name == "main", r.Body
		}
		var walk func(ast.Node, bool)
		walk = func(node ast.Node, inLit bool) {
			if node == nil {
				return
			}
			ast.Inspect(node, func(cur ast.Node) bool {
				if fl, ok := cur.(*ast.FuncLit); ok {
					walk(fl.Body, true)
					return false
				}
				if cur != nil && !isAllowed(p, m, cur) {
					checkSpawnNode(p, root, isMain, inLit, cur)
				}
				return cur != nil
			})
		}
		walk(walkRoot, false)
	})
	return nil, nil
}

var highCardAttrKeys = []string{
	"user_id", "order_id", "request_id", "trace_id", "span_id", "ip", "email",
	"token", "user.id", "client.address", "enduser.id", "session.id", "url.full",
}

func isHighCardKey(k string) bool {
	rep := strings.NewReplacer(".", "", "_", "")
	norm := rep.Replace(strings.ToLower(k))
	return slices.ContainsFunc(highCardAttrKeys, func(hk string) bool { return rep.Replace(hk) == norm })
}

func collectAttrExprs(p *analysis.Pass, e ast.Expr, seen map[*types.Var]bool, out *[]ast.Node) {
	switch v := ast.Unparen(e).(type) {
	case *ast.Ident:
		if vr, ok := p.TypesInfo.ObjectOf(v).(*types.Var); ok && !seen[vr] {
			seen[vr] = true
			rhs, _ := resolveVarExprs(p, vr)
			for _, r := range rhs {
				collectAttrExprs(p, r, seen, out)
			}
		}
	case *ast.CompositeLit:
		if isExactNamed(p.TypesInfo.TypeOf(v), otelAttrPkg, "KeyValue") {
			*out = append(*out, v)
			return
		}
		for _, el := range v.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); ok {
				el = kv.Value
			}
			collectAttrExprs(p, el, seen, out)
		}
	case *ast.CallExpr:
		*out = append(*out, v)
		for _, a := range v.Args {
			collectAttrExprs(p, a, seen, out)
		}
	}
}

func unwrapAttrValue(p *analysis.Pass, e ast.Expr) ast.Expr {
	if c, ok := ast.Unparen(e).(*ast.CallExpr); ok && len(c.Args) == 1 {
		if f, _ := funcObj(p, c); isPkg(f, otelAttrPkg, true) && strings.HasSuffix(f.Name(), "Value") {
			return c.Args[0]
		}
	}
	return e
}

func runGGO014(p *analysis.Pass) (any, error) {
	seen := map[ast.Node]bool{}
	attrFns := []string{"String", "Int", "Int64", "Float64", "Bool", "StringSlice", "IntSlice"}
	visitProd(p, "GGO014", []ast.Node{(*ast.CallExpr)(nil)}, func(n ast.Node, m allowSet) {
		root := n.(*ast.CallExpr)
		f, _ := funcObj(p, root)
		if !isPkg(f, otelMetricPkg, false) ||
			!slices.Contains([]string{"Add", "Record", "WithAttributes", "WithAttributeSet"}, f.Name()) {
			return
		}
		var nodes []ast.Node
		seenVar := map[*types.Var]bool{}
		for _, a := range root.Args {
			collectAttrExprs(p, a, seenVar, &nodes)
		}
		for _, item := range nodes {
			if seen[item] || isAllowed(p, m, item) {
				continue
			}
			var key string
			var valExpr ast.Expr
			switch x := item.(type) {
			case *ast.CompositeLit:
				for _, el := range x.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if k := exprText(kv.Key); k == "Key" {
							key = textConst(p, kv.Value)
						} else if k == "Value" {
							valExpr = unwrapAttrValue(p, kv.Value)
						}
					}
				}
			case *ast.CallExpr:
				attr, fsel := funcObj(p, x)
				if attr == nil || attr.Pkg() == nil {
					continue
				}
				pp := attr.Pkg().Path()
				switch {
				case pp == otelAttrPkg && attr.Signature().Recv() == nil &&
					slices.Contains(attrFns, attr.Name()) && len(x.Args) == 2:
					key, valExpr = textConst(p, x.Args[0]), x.Args[1]
				case pp == otelAttrPkg && fsel != nil && attr.Signature().Recv() != nil &&
					isNamed(attr.Signature().Recv().Type(), otelAttrPkg, "Key") && len(x.Args) == 1:
					src := fsel.X
					if kc, ok := ast.Unparen(src).(*ast.CallExpr); ok && len(kc.Args) == 1 {
						src = kc.Args[0]
					}
					key, valExpr = textConst(p, src), x.Args[0]
				case strings.HasPrefix(pp, otelSemconvPref) && len(x.Args) == 1:
					key, valExpr = attr.Name(), x.Args[0]
				default:
					continue
				}
			}
			seen[item] = true
			if (key != "" && isHighCardKey(key)) || (valExpr != nil && isHighCardinalityExpr(p, valExpr)) {
				p.Reportf(item.Pos(), "high-cardinality OTel metric attribute %q", strings.ToLower(key))
			}
		}
	})
	return nil, nil
}
