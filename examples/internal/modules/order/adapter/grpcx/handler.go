// Package grpcx mounts the exact same order/app.Service onto contrib/transport/grpc
// using a zero-global JSON codec so no generated protobuf code is needed.
package grpcx

import (
	"context"
	"encoding/json"
	"errors"

	grpctransport "github.com/RunningShrimp/ggo/contrib/transport/grpc"
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/adapter/httpx"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/app"
	ordercontract "github.com/RunningShrimp/ggo/examples/internal/modules/order/contract"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/domain"
	"google.golang.org/grpc"
	"google.golang.org/grpc/mem"
)

const (
	ServiceName  = "ggo.order.v1.OrderService"
	MethodCreate = "/" + ServiceName + "/CreateOrder"
	MethodGet    = "/" + ServiceName + "/GetOrder"
	MethodPay    = "/" + ServiceName + "/PayOrder"
	MethodCancel = "/" + ServiceName + "/CancelOrder"
)

// JSONCodec implements grpc/encoding.CodecV2 without init() global registration.
type JSONCodec struct{}

func (JSONCodec) Name() string { return "json" }

func (JSONCodec) Marshal(v any) (mem.BufferSlice, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return mem.BufferSlice{mem.SliceBuffer(b)}, nil
}

func (JSONCodec) Unmarshal(data mem.BufferSlice, v any) error {
	return json.Unmarshal(data.Materialize(), v)
}

// CreateReq is the gRPC request payload for CreateOrder.
type CreateReq struct {
	SKU            string `json:"sku"`
	Quantity       int    `json:"quantity"`
	IdempotencyKey string `json:"idempotency_key,omitempty"`
}

// ActionReq is the gRPC request payload for GetOrder/PayOrder/CancelOrder.
type ActionReq struct {
	ID string `json:"id"`
}

// Server adapts order/app.Service to gRPC handlers.
type Server struct {
	svc *app.Service
}

func (s *Server) CreateOrder(ctx context.Context, req *CreateReq) (*ordercontract.OrderSummary, error) {
	o, err := s.svc.Create(ctx, app.CreateCommand{
		Actor:          actorFrom(ctx),
		SKU:            req.SKU,
		Quantity:       req.Quantity,
		IdempotencyKey: req.IdempotencyKey,
	})
	if err != nil {
		return nil, err
	}
	out := toSummary(o)
	return &out, nil
}

func (s *Server) GetOrder(ctx context.Context, req *ActionReq) (*ordercontract.OrderSummary, error) {
	o, err := s.svc.Get(ctx, app.ActionCommand{Actor: actorFrom(ctx), OrderID: req.ID})
	if err != nil {
		return nil, err
	}
	out := toSummary(o)
	return &out, nil
}

func (s *Server) PayOrder(ctx context.Context, req *ActionReq) (*ordercontract.OrderSummary, error) {
	o, err := s.svc.Pay(ctx, app.ActionCommand{Actor: actorFrom(ctx), OrderID: req.ID})
	if err != nil {
		return nil, err
	}
	out := toSummary(o)
	return &out, nil
}

func (s *Server) CancelOrder(ctx context.Context, req *ActionReq) (*ordercontract.OrderSummary, error) {
	o, err := s.svc.Cancel(ctx, app.ActionCommand{Actor: actorFrom(ctx), OrderID: req.ID})
	if err != nil {
		return nil, err
	}
	out := toSummary(o)
	return &out, nil
}

func actorFrom(ctx context.Context) app.Actor {
	p, _ := contract.PrincipalFromContext(ctx)
	return app.Actor{Subject: p.Subject, Tenant: p.Tenant, IsAdmin: p.HasPerm("order:admin")}
}

func toSummary(o *domain.Order) ordercontract.OrderSummary {
	return ordercontract.OrderSummary{
		ID:          o.ID,
		Tenant:      o.Tenant,
		OwnerID:     o.OwnerID,
		SKU:         o.SKU,
		Quantity:    o.Quantity,
		UnitCents:   o.UnitCents,
		AmountCents: o.AmountCents,
		Status:      string(o.Status),
		ExpiresAt:   o.ExpiresAt,
		CreatedAt:   o.CreatedAt,
	}
}

func makeUnaryHandler[Req any](
	fullMethod string,
	fn func(*Server, context.Context, *Req) (*ordercontract.OrderSummary, error),
) grpc.MethodHandler {
	return func(srv any, ctx context.Context, dec func(any) error, interceptor grpc.UnaryServerInterceptor) (any, error) {
		in := new(Req)
		if err := dec(in); err != nil {
			return nil, err
		}
		if interceptor == nil {
			return fn(srv.(*Server), ctx, in)
		}
		info := &grpc.UnaryServerInfo{Server: srv, FullMethod: fullMethod}
		return interceptor(ctx, in, info, func(ctx context.Context, req any) (any, error) {
			return fn(srv.(*Server), ctx, req.(*Req))
		})
	}
}

// ServiceDesc returns the gRPC service descriptor for OrderService.
func ServiceDesc() grpc.ServiceDesc {
	return grpc.ServiceDesc{
		ServiceName: ServiceName,
		HandlerType: (*any)(nil),
		Methods: []grpc.MethodDesc{
			{MethodName: "CreateOrder", Handler: makeUnaryHandler(MethodCreate, (*Server).CreateOrder)},
			{MethodName: "GetOrder", Handler: makeUnaryHandler(MethodGet, (*Server).GetOrder)},
			{MethodName: "PayOrder", Handler: makeUnaryHandler(MethodPay, (*Server).PayOrder)},
			{MethodName: "CancelOrder", Handler: makeUnaryHandler(MethodCancel, (*Server).CancelOrder)},
		},
	}
}

// Option configures NewTransport construction (GGO008).
type Option func(*cfg) error

type cfg struct {
	svc          *app.Service
	addr         string
	verifier     contract.AuthVerifier
	interceptors []grpc.UnaryServerInterceptor
}

func WithService(svc *app.Service) Option {
	return func(c *cfg) error {
		if svc == nil {
			return errors.New("order/grpcx: nil service")
		}
		c.svc = svc
		return nil
	}
}

func WithAddr(addr string) Option {
	return func(c *cfg) error {
		if addr == "" {
			return errors.New("order/grpcx: empty addr")
		}
		c.addr = addr
		return nil
	}
}

func WithAuthVerifier(v contract.AuthVerifier) Option {
	return func(c *cfg) error {
		c.verifier = v
		return nil
	}
}

func WithUnaryInterceptors(its ...grpc.UnaryServerInterceptor) Option {
	return func(c *cfg) error {
		c.interceptors = append(c.interceptors, its...)
		return nil
	}
}

// NewTransport builds a contrib/transport/grpc.Transport serving order/app.Service
// with explicit per-method auth policies and httpxadapter.ErrorMapper.
func NewTransport(opts ...Option) (*grpctransport.Transport, error) {
	c := cfg{addr: "127.0.0.1:9090"}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("order/grpcx: nil option")
		}
		if err := opt(&c); err != nil {
			return nil, err
		}
	}
	if c.svc == nil {
		return nil, errors.New("order/grpcx: service is required")
	}
	if contract.IsNil(c.verifier) {
		return nil, errors.New("order/grpcx: auth verifier is required")
	}
	a, ok := c.verifier.(contract.Authenticator)
	if !ok {
		a = contract.HTTPAuthAdapter(c.verifier)
	}
	desc := ServiceDesc()
	srv := &Server{svc: c.svc}
	return grpctransport.New(
		grpctransport.WithName("order-grpc"),
		grpctransport.WithAddr(c.addr),
		grpctransport.WithErrorMapper(httpxadapter.ErrorMapper),
		grpctransport.WithServerOptions(grpc.ForceServerCodecV2(JSONCodec{})),
		grpctransport.WithVerifier(grpctransport.AuthenticatorAdapter(a)),
		grpctransport.WithUnaryInterceptors(c.interceptors...),
		grpctransport.WithMethodPolicy(MethodCreate, grpctransport.MethodPolicy{
			Policy: contract.PolicyRequirePerm,
			Perm:   "order:create",
		}),
		grpctransport.WithMethodPolicy(MethodGet, grpctransport.MethodPolicy{
			Policy: contract.PolicyRequireAuth,
		}),
		grpctransport.WithMethodPolicy(MethodPay, grpctransport.MethodPolicy{
			Policy: contract.PolicyRequirePerm,
			Perm:   "order:pay",
		}),
		grpctransport.WithMethodPolicy(MethodCancel, grpctransport.MethodPolicy{
			Policy: contract.PolicyRequirePerm,
			Perm:   "order:cancel",
		}),
		grpctransport.WithRegister(func(gs *grpc.Server) {
			gs.RegisterService(&desc, srv)
		}),
	)
}
