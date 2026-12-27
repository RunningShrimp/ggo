package contract

import (
	"go/ast"
	"go/types"
	"maps"
	"net/url"
	"path"
	"slices"
	"strings"

	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/types/typeutil"
)

type ServiceNode struct {
	Module     string   `json:"module"`
	HTTP       []Route  `json:"http,omitempty"`
	GRPC       []string `json:"grpc,omitempty"`
	Connect    []string `json:"connect,omitempty"`
	Subscribes []string `json:"subscribes,omitempty"`
	Publishes  []string `json:"publishes,omitempty"`
	Clients    []string `json:"clients,omitempty"`
}

type TopologyEdge struct {
	From       string `json:"from"`
	To         string `json:"to"`
	Kind       string `json:"kind"`
	Target     string `json:"target"`
	File       string `json:"file"`
	Line       int    `json:"line"`
	Incomplete string `json:"incomplete,omitempty"`
}

func (r *MapReport) scan(s *ServiceNode, p *packages.Package, c *ast.CallExpr, file string) {
	fn, _ := typeutil.Callee(p.TypesInfo, c).(*types.Func)
	if fn == nil || fn.Pkg() == nil || len(c.Args) == 0 {
		return
	}
	pkg, name := fn.Pkg().Path(), fn.Name()
	arg := func(i int, field string) string {
		if i >= len(c.Args) {
			return ""
		}
		expr := c.Args[i]
		if field != "" {
			expr = literalField(expr, field)
		}
		v, _ := strConst(p.TypesInfo, expr)
		return v
	}
	const ggo = "github.com/RunningShrimp/ggo/"
	kind, target, dest := "", "", &s.Clients
	switch {
	case pkg == ggo+"core/spi" && name == "Publish":
		kind, target, dest = "mq", arg(1, "Topic"), &s.Publishes
	case pkg == ggo+"core/spi" && (name == "Subscribe" || name == "SubscribeDelivery"):
		target, dest = arg(1, ""), &s.Subscribes
		if target == "" {
			r.Edges = append(r.Edges, TopologyEdge{To: s.Module, Kind: "mq", File: file, Line: p.Fset.Position(c.Pos()).Line})
		}
	case pkg == ggo+"contrib/transport/grpc" && name == "WithMethodPolicy":
		target, dest = arg(0, ""), &s.GRPC
	case pkg == ggo+"contrib/transport/connect" && name == "WithProcedurePolicy":
		target, dest = arg(0, ""), &s.Connect
	case pkg == ggo+"kit/client" && name == "WithResolverTarget":
		kind, target = "grpc", arg(0, "Service")
	case pkg == ggo+"kit/client" && (name == "Select" || name == "Snapshot"):
		kind, target = "http", arg(1, "")
	case pkg == "google.golang.org/grpc" && name == "Invoke":
		kind, target = "grpc", arg(1, "")
	case pkg == "google.golang.org/grpc" && name == "NewStream":
		kind, target = "grpc", arg(2, "")
	case pkg == "net/http" && (fn.Signature().Recv() == nil || strings.HasPrefix(fn.FullName(), "(*net/http.Client).")):
		i, ok := map[string]int{"Get": 0, "Post": 0, "Head": 0, "PostForm": 0, "NewRequest": 1, "NewRequestWithContext": 2}[name]
		if !ok {
			return
		}
		kind = "http"
		if u, err := url.Parse(arg(i, "")); err == nil {
			target = u.Hostname()
		}
	default:
		// Pair generated constructors with their registration function in the same package.
		service := strings.TrimSuffix(strings.TrimPrefix(name, "New"), "Client")
		switch {
		case strings.HasPrefix(name, "Register") && strings.HasSuffix(name, "Server"):
			target, dest = pkg+"."+strings.TrimSuffix(strings.TrimPrefix(name, "Register"), "Server"), &s.GRPC
		case strings.HasSuffix(pkg, "connect") && strings.HasPrefix(name, "New") && strings.HasSuffix(name, "Handler"):
			target, dest = pkg+"."+strings.TrimSuffix(strings.TrimPrefix(name, "New"), "Handler"), &s.Connect
		case name == "New"+service+"Client" && fn.Pkg().Scope().Lookup("Register"+service+"Server") != nil:
			kind, target = "grpc", pkg+"."+service
		case name == "New"+service+"Client" && fn.Pkg().Scope().Lookup("New"+service+"Handler") != nil:
			kind, target = "connect", pkg+"."+service
		default:
			return
		}
	}
	if target != "" && !slices.Contains(*dest, target) {
		*dest = append(*dest, target)
	}
	if kind != "" {
		r.Edges = append(r.Edges, TopologyEdge{From: s.Module, Kind: kind, Target: target, File: file, Line: p.Fset.Position(c.Pos()).Line})
	}
}

func (r *MapReport) link(nodes map[string]*ServiceNode) {
	for _, name := range slices.Sorted(maps.Keys(nodes)) {
		s := nodes[name]
		r.Services = append(r.Services, *s)
		r.Impact[name] = append(r.Impact[name], s.Publishes...)
		for _, key := range slices.Concat(s.Subscribes, s.GRPC, s.Connect) {
			r.Impact[key] = append(r.Impact[key], name)
		}
		for _, route := range s.HTTP {
			r.Impact[route.Method+" "+route.Path] = append(r.Impact[route.Method+" "+route.Path], name)
		}
	}
	calls := r.Edges
	r.Edges = nil
	for _, e := range calls {
		var matched []string
		for _, s := range r.Services {
			accepts := map[string][]string{"mq": s.Subscribes, "grpc": s.GRPC, "connect": s.Connect}[e.Kind]
			if slices.Contains(accepts, e.Target) || e.Kind != "mq" && (s.Module == e.Target || path.Base(s.Module) == e.Target) {
				matched = append(matched, s.Module)
			}
		}
		if len(matched) > 1 && e.Kind != "mq" {
			matched, e.Incomplete = nil, "ambiguous target"
		}
		if e.Target == "" {
			e.Incomplete = "dynamic target"
		}
		if len(matched) == 0 {
			r.Edges = append(r.Edges, e)
		}
		for _, e.To = range matched {
			r.Edges = append(r.Edges, e)
			if e.Kind != "mq" {
				r.Impact[e.To] = append(r.Impact[e.To], e.From)
				r.Impact[e.Target] = append(r.Impact[e.Target], e.From)
			}
		}
	}
	// Compute reverse reachability independently of map iteration order and cycles.
	links := r.Impact
	r.Impact = map[string][]string{}
	for origin := range links {
		seen := map[string]bool{origin: true}
		queue := []string{origin}
		for i := 0; i < len(queue); i++ {
			for _, to := range links[queue[i]] {
				if !seen[to] {
					queue = append(queue, to)
					seen[to] = true
				}
			}
		}
		if len(queue) > 1 {
			slices.Sort(queue[1:])
			r.Impact[origin] = queue[1:]
		}
	}
}
