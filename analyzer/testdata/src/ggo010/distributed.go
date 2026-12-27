package endpoint

import (
	"context"
	"ggo010/rpc"
	adapter "github.com/RunningShrimp/ggo/contrib/transport/connect"
	transport "github.com/RunningShrimp/ggo/contrib/transport/grpc"
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
	"google.golang.org/grpc"
	health "google.golang.org/grpc/health/grpc_health_v1"
)

func register(g *grpc.Server) { var impl rpc.OrdersServer; rpc.RegisterOrdersServer(g, impl) }
func grpcPolicy(s rpc.OrdersServer, h health.HealthServer) {
	transport.New( // want "auth policy.*Cancel"
		transport.WithMethodPolicy(rpc.Orders_Create_FullMethodName, transport.MethodPolicy{Policy: contract.PolicyPublic}),
		transport.WithMethodPolicy(rpc.Orders_Cancel_FullMethodName, transport.MethodPolicy{Policy: contract.PolicyRequirePerm, Perm: " "}),
		transport.WithRegister(func(g *grpc.Server) { rpc.RegisterOrdersServer(g, s) }))
	transport.New( // want "auth policy.*Create"
		transport.WithMethodPolicy("/wrong.Orders/Create", transport.MethodPolicy{Policy: contract.PolicyPublic}),
		transport.WithMethodPolicy(rpc.Orders_Create_FullMethodName, transport.MethodPolicy{Policy: contract.PolicyUnset}),
		transport.WithMethodPolicy(rpc.Orders_Cancel_FullMethodName, transport.MethodPolicy{Policy: contract.PolicyRequireAuth}),
		transport.WithRegister(register))
	transport.New(transport.WithRegister(register),
		transport.WithMethodPolicy(rpc.Orders_Create_FullMethodName, transport.MethodPolicy{Policy: contract.PolicyRequirePerm, Perm: "create"}),
		transport.WithMethodPolicy(rpc.Orders_Cancel_FullMethodName, transport.MethodPolicy{Policy: contract.PolicyRequireAuth}))
	transport.New(transport.WithRegister(func(g *grpc.Server) { health.RegisterHealthServer(g, h) }))
}
func connectPolicy(a *adapter.Adapter) {
	a.Mount(nil, "/shop.Orders/", nil)                        // want "auth policy"
	a.Mount(nil, "/shop.Orders/", nil, httpx.RequirePerm("")) // want "auth policy"
	a.Mount(nil, "/shop.Orders/", nil, httpx.Public())
	a.Mount(nil, "/shop.Orders/", nil, httpx.RequireAuth())
	checked, _ := adapter.New(adapter.WithProcedurePolicy("/shop.Orders/Create", adapter.ProcedurePolicy{Policy: contract.PolicyRequireAuth}))
	checked.Mount(nil, "/shop.Orders/", nil)
	checked.Mount(nil, "/shop.Products/", nil) // want "auth policy"
}
func WithMessageAuth(h func(context.Context, spi.Message) error) func(context.Context, spi.Message) error {
	return h
}
func queues(ctx context.Context, sub spi.Subscriber, fn func(context.Context, spi.Message) error) {
	sub.Subscribe(ctx, "unsafe", fn) // want "auth policy"
	sub.Subscribe(ctx, "safe", WithMessageAuth(fn))
	// ggo:allow GGO010 fixture local trusted queue
	sub.Subscribe(ctx, "local", fn)
}
func dynamic(reg func(*grpc.Server)) {
	transport.New(transport.WithRegister(reg)) // want "auth policy"
}
func reassigned() {
	a, _ := adapter.New(adapter.WithProcedurePolicy("/shop.Orders/Create", adapter.ProcedurePolicy{Policy: contract.PolicyPublic}))
	a, _ = adapter.New()
	a.Mount(nil, "/shop.Orders/", nil) // want "auth policy"
}
