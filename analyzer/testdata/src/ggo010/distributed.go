package endpoint

import (
	"context"
	"ggo010/rpc"
	natsbroker "github.com/RunningShrimp/ggo/contrib/broker/nats"
	adapter "github.com/RunningShrimp/ggo/contrib/transport/connect"
	transport "github.com/RunningShrimp/ggo/contrib/transport/grpc"
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
	"google.golang.org/grpc"
	health "google.golang.org/grpc/health/grpc_health_v1"
)

type holder struct{ s rpc.OrdersServer }

func (h holder) register(g *grpc.Server) { rpc.RegisterOrdersServer(g, h.s) }
func regViaHelper(g *grpc.Server, s rpc.OrdersServer) {
	registerHelper(g, s)
}
func registerHelper(g *grpc.Server, s rpc.OrdersServer) { rpc.RegisterOrdersServer(g, s) }

func register(g *grpc.Server) { var impl rpc.OrdersServer; rpc.RegisterOrdersServer(g, impl) }
func grpcPolicy(s rpc.OrdersServer, h health.HealthServer, desc *grpc.ServiceDesc, extra transport.Option) {
	transport.New( // want "auth policy.*Cancel"
		transport.WithMethodPolicy(rpc.Orders_Create_FullMethodName, transport.MethodPolicy{Policy: contract.PolicyPublic}),
		transport.WithMethodPolicy(rpc.Orders_Cancel_FullMethodName, transport.MethodPolicy{Policy: contract.PolicyRequirePerm, Perm: " "}),
		transport.WithRegister(func(g *grpc.Server) { rpc.RegisterOrdersServer(g, s) }))
	transport.New( // want "auth policy.*Create"
		transport.WithMethodPolicy("/wrong.Orders/Create", transport.MethodPolicy{Policy: contract.PolicyPublic}),
		transport.WithMethodPolicy(rpc.Orders_Create_FullMethodName, transport.MethodPolicy{Policy: contract.PolicyUnset}),
		transport.WithMethodPolicy(rpc.Orders_Cancel_FullMethodName, transport.MethodPolicy{Policy: contract.PolicyRequireAuth}),
		transport.WithRegister(register))
	tr, _ := transport.New(transport.WithRegister(register),
		transport.WithMethodPolicy(rpc.Orders_Create_FullMethodName, transport.MethodPolicy{Policy: contract.PolicyRequirePerm, Perm: "create"}),
		transport.WithMethodPolicy(rpc.Orders_Cancel_FullMethodName, transport.MethodPolicy{Policy: contract.PolicyRequireAuth}))
	transport.New(transport.WithRegister(func(g *grpc.Server) { health.RegisterHealthServer(g, h) }))
	hd := holder{s: s}
	transport.New(transport.WithRegister(hd.register), // want "auth policy.*Cancel"
		transport.WithMethodPolicy(rpc.Orders_Create_FullMethodName, transport.MethodPolicy{Policy: contract.PolicyRequireAuth}))
	transport.New(transport.WithRegister(func(g *grpc.Server) { regViaHelper(g, s) }), // want "auth policy.*Create"
		transport.WithMethodPolicy(rpc.Orders_Cancel_FullMethodName, transport.MethodPolicy{Policy: contract.PolicyRequireAuth}))
	transport.New(extra)                     // want "non-inline option"
	rpc.RegisterOrdersServer(tr.Server(), s) // want "outside grpctransport.WithRegister"
	tr.Server().RegisterService(desc, s)     // want "outside grpctransport.WithRegister"
	regVar := func(g *grpc.Server) { rpc.RegisterOrdersServer(g, s) }
	transport.New(transport.WithRegister(regVar)) // want "auth policy.*Create" "auth policy.*Cancel"
}

func orderServiceDesc() grpc.ServiceDesc {
	return grpc.ServiceDesc{
		ServiceName: "shop.Orders",
		Methods: []grpc.MethodDesc{
			{MethodName: "Create"},
		},
		Streams: []grpc.StreamDesc{
			{StreamName: "Watch"},
		},
	}
}

func grpcRegisterService(s rpc.OrdersServer, dynName string, extDesc *grpc.ServiceDesc) {
	desc := orderServiceDesc()
	transport.New(
		transport.WithMethodPolicy("/shop.Orders/Create", transport.MethodPolicy{Policy: contract.PolicyRequireAuth}),
		transport.WithMethodPolicy("/shop.Orders/Watch", transport.MethodPolicy{Policy: contract.PolicyRequirePerm, Perm: "watch"}),
		transport.WithRegister(func(g *grpc.Server) { g.RegisterService(&desc, s) }),
	)
	transport.New( // want "missing gRPC auth policy for /shop.Orders/Watch"
		transport.WithMethodPolicy("/shop.Orders/Create", transport.MethodPolicy{Policy: contract.PolicyRequireAuth}),
		transport.WithRegister(func(g *grpc.Server) { g.RegisterService(&desc, s) }),
	)
	inline := grpc.ServiceDesc{
		ServiceName: "shop.Items",
		Methods:     []grpc.MethodDesc{{MethodName: "Get"}},
	}
	transport.New(
		transport.WithMethodPolicy("/shop.Items/Get", transport.MethodPolicy{Policy: contract.PolicyPublic}),
		transport.WithRegister(func(g *grpc.Server) { g.RegisterService(&inline, s) }),
	)
	transport.New( // want "cannot verify gRPC auth policy for RegisterService"
		transport.WithMethodPolicy("/shop.Items/Get", transport.MethodPolicy{Policy: contract.PolicyPublic}),
		transport.WithRegister(func(g *grpc.Server) {
			g.RegisterService(&grpc.ServiceDesc{
				ServiceName: "shop.Items",
				Methods:     []grpc.MethodDesc{{MethodName: dynName}},
			}, s)
		}),
	)
	transport.New( // want "cannot verify gRPC auth policy for RegisterService"
		transport.WithRegister(func(g *grpc.Server) { g.RegisterService(extDesc, s) }),
	)
	mut := orderServiceDesc()
	mut.Methods = append(mut.Methods, grpc.MethodDesc{MethodName: "Extra"})
	transport.New( // want "cannot verify gRPC auth policy for RegisterService"
		transport.WithMethodPolicy("/shop.Orders/Create", transport.MethodPolicy{Policy: contract.PolicyRequireAuth}),
		transport.WithMethodPolicy("/shop.Orders/Watch", transport.MethodPolicy{Policy: contract.PolicyRequireAuth}),
		transport.WithRegister(func(g *grpc.Server) { g.RegisterService(&mut, s) }),
	)
}
func connectPolicy(a *adapter.Adapter, impl rpc.OrdersHandler) {
	a.Mount(nil, "/shop.Orders/", nil)                        // want "auth policy"
	a.Mount(nil, "/shop.Orders/", nil, httpx.RequirePerm("")) // want "auth policy"
	a.Mount(nil, "/shop.Orders/", nil, httpx.Public())        // want "auth policy"
	a.Mount(nil, "/shop.Orders/", nil, httpx.RequireAuth())   // want "auth policy"
	checked, _ := adapter.New(adapter.WithProcedurePolicy("/shop.Orders/Create", adapter.ProcedurePolicy{Policy: contract.PolicyRequireAuth}))
	checked.Mount(nil, "/shop.Orders/", nil) // want "auth policy"
	p, h := rpc.NewOrdersHandler(impl)
	checked.Mount(nil, p, h) // want "auth policy"
	mount := checked.Mount
	mount(nil, p, h) // want "auth policy"
	full, _ := adapter.New(
		adapter.WithProcedurePolicy("/shop.Orders/Create", adapter.ProcedurePolicy{Policy: contract.PolicyRequireAuth}),
		adapter.WithProcedurePolicy("/shop.Orders/Cancel", adapter.ProcedurePolicy{Policy: contract.PolicyRequireAuth}),
	)
	full.Mount(nil, p, h)
	checked.Mount(nil, "/shop.Products/", nil) // want "auth policy"
}
func WithMessageAuth(h func(context.Context, spi.Message) error) func(context.Context, spi.Message) error {
	return h
}
func queues(ctx context.Context, sub spi.Subscriber, ds spi.DeliverySubscriber, fn func(context.Context, spi.Message) error) {
	sub.Subscribe(ctx, "unsafe", fn)                                                                        // want "auth policy"
	sub.Subscribe(ctx, "fake", WithMessageAuth(fn))                                                         // want "auth policy"
	sub.Subscribe(ctx, "body", func(context.Context, spi.Message) error { _ = httpx.Public(); return nil }) // want "auth policy"
	sub.Subscribe(ctx, "cleared", func(c context.Context, _ spi.Message) error {
		_ = contract.ClearPrincipal(c)
		return nil
	})
	ds.SubscribeDelivery(ctx, "unsafe-deliv", func(context.Context, spi.Delivery) error { return nil }) // want "auth policy"
	b, _ := natsbroker.New(natsbroker.WithInvokerMiddleware(func(c context.Context) { _ = contract.ClearPrincipal(c) }))
	b.Subscribe(ctx, "mw-ok", fn)
	b.SubscribeDelivery(ctx, "mw-deliv-ok", func(context.Context, spi.Delivery) error { return nil })
	bNil, _ := natsbroker.New(natsbroker.WithInvokerMiddleware(nil))
	bNil.Subscribe(ctx, "mw-nil", fn) // want "auth policy"
	bLit, _ := natsbroker.New(natsbroker.WithInvokerMiddleware(struct{}{}))
	bLit.Subscribe(ctx, "mw-lit", fn) // want "auth policy"
	bNoop, _ := natsbroker.New(natsbroker.WithInvokerMiddleware(func() {}))
	bNoop.Subscribe(ctx, "mw-noop", fn) // want "auth policy"
	b, _ = natsbroker.New()
	b.Subscribe(ctx, "mw-lost", fn) // want "auth policy"
	// ggo:allow GGO010 fixture local trusted queue
	sub.Subscribe(ctx, "local", fn)
}
func dynamic(reg func(*grpc.Server)) {
	transport.New(transport.WithRegister(reg)) // want "dynamic registration"
}
func reassigned(impl rpc.OrdersHandler) {
	a, _ := adapter.New(adapter.WithProcedurePolicy("/shop.Orders/Create", adapter.ProcedurePolicy{Policy: contract.PolicyPublic}))
	a, _ = adapter.New()
	a.Mount(nil, "/shop.Orders/", nil) // want "auth policy"
	var s struct{ conn *adapter.Adapter }
	p, h := rpc.NewOrdersHandler(impl)
	s.conn, _ = adapter.New(
		adapter.WithProcedurePolicy("/shop.Orders/Create", adapter.ProcedurePolicy{Policy: contract.PolicyRequireAuth}),
		adapter.WithProcedurePolicy("/shop.Orders/Cancel", adapter.ProcedurePolicy{Policy: contract.PolicyRequireAuth}),
	)
	s.conn.Mount(nil, p, h)
	s.conn, _ = adapter.New()
	s.conn.Mount(nil, p, h) // want "auth policy"
}
