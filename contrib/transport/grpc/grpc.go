// Package grpctransport adapts google.golang.org/grpc to core/host.Transport
// (RoleEntry) with bidirectional contract.Error mapping, fail-closed auth
// policy enforcement, and panic recovery.
package grpctransport

import (
	"context"
	"errors"
	"fmt"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/peer"
	"log/slog"
	"maps"
	"net"
	"runtime/debug"
	"strings"
	"sync"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"slices"
)

const (
	defaultName          = "grpc"
	defaultAddr          = "127.0.0.1:9090"
	internalErrorMessage = "internal server error"
)

var _ host.Transport = (*Transport)(nil)

// MethodPolicy declares explicit authentication policy for a gRPC full method name.
type MethodPolicy struct {
	Policy contract.AuthPolicy
	Perm   string
}

// Verifier authenticates an incoming gRPC call using its metadata.
type Verifier func(ctx context.Context, md metadata.MD) (contract.Principal, error)

// Deprecated: use AuthenticatorAdapter with contract.Authenticator instead.
func HTTPVerifierAdapter(v contract.AuthVerifier) Verifier {
	return AuthenticatorAdapter(contract.HTTPAuthAdapter(v))
}
func AuthenticatorAdapter(a contract.Authenticator) Verifier {
	if contract.IsNil(a) {
		return nil
	}
	return func(ctx context.Context, md metadata.MD) (contract.Principal, error) {
		c := contract.Credentials{Metadata: md.Copy()}
		if scheme, token, ok := strings.Cut(c.Get("authorization"), " "); ok && scheme != "" {
			c.Scheme, c.Token = strings.ToLower(scheme), strings.TrimSpace(token)
		}
		if p, ok := peer.FromContext(ctx); ok {
			if p.Addr != nil {
				c.RemoteAddr = p.Addr.String()
			}
			if info, ok := p.AuthInfo.(credentials.TLSInfo); ok {
				c.TLS = &info.State
			}
		}
		return a.Authenticate(ctx, c)
	}
}

// Option configures a gRPC Transport.
type Option func(*config) error

type config struct {
	name         string
	addr         string
	listener     net.Listener
	logger       *slog.Logger
	verifier     Verifier
	policies     map[string]MethodPolicy
	errorMapper  contract.ErrorMapper
	serverOpts   []grpc.ServerOption
	interceptors []grpc.UnaryServerInterceptor
	register     func(*grpc.Server)
}

func WithName(name string) Option {
	return func(c *config) error {
		if name == "" {
			return errors.New("grpctransport: name must be non-empty")
		}
		c.name = name
		return nil
	}
}

func WithAddr(addr string) Option {
	return func(c *config) error {
		if addr == "" {
			return errors.New("grpctransport: addr must be non-empty")
		}
		c.addr = addr
		return nil
	}
}

func WithListener(l net.Listener) Option {
	return func(c *config) error {
		if l == nil {
			return errors.New("grpctransport: listener must not be nil")
		}
		c.listener = l
		return nil
	}
}

func WithLogger(l *slog.Logger) Option {
	return func(c *config) error {
		if l == nil {
			return errors.New("grpctransport: logger must not be nil")
		}
		c.logger = l
		return nil
	}
}

func WithVerifier(v Verifier) Option {
	return func(c *config) error {
		if v == nil {
			return errors.New("grpctransport: verifier must not be nil")
		}
		c.verifier = v
		return nil
	}
}

func WithMethodPolicy(fullMethod string, policy MethodPolicy) Option {
	return func(c *config) error {
		if fullMethod == "" {
			return errors.New("grpctransport: fullMethod must be non-empty")
		}
		if policy.Policy == contract.PolicyUnset || policy.Policy > contract.PolicyRequirePerm {
			return fmt.Errorf("grpctransport: invalid auth policy %d for %s", policy.Policy, fullMethod)
		}
		if policy.Policy == contract.PolicyRequirePerm && strings.TrimSpace(policy.Perm) == "" {
			return fmt.Errorf("grpctransport: empty perm for PolicyRequirePerm on %s", fullMethod)
		}
		if c.policies == nil {
			c.policies = make(map[string]MethodPolicy)
		}
		if _, dup := c.policies[fullMethod]; dup {
			return fmt.Errorf("grpctransport: duplicate method policy for %s", fullMethod)
		}
		c.policies[fullMethod] = policy
		return nil
	}
}

func WithErrorMapper(mapper contract.ErrorMapper) Option {
	return func(c *config) error {
		if mapper == nil {
			return errors.New("grpctransport: error mapper must not be nil")
		}
		c.errorMapper = mapper
		return nil
	}
}

func WithServerOptions(opts ...grpc.ServerOption) Option {
	return func(c *config) error {
		c.serverOpts = append(c.serverOpts, opts...)
		return nil
	}
}

func UnaryInvokerMiddleware(mws ...spi.Middleware) grpc.UnaryServerInterceptor {
	mws = slices.Clone(mws)
	for _, mw := range mws {
		if mw == nil {
			return nil
		}
	}
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		md, _ := metadata.FromIncomingContext(ctx)
		fields := make(map[string]string, len(md))
		for k, v := range md {
			lk := strings.ToLower(k)
			if len(v) > 0 && !strings.HasPrefix(lk, ":") {
				fields[lk] = v[0]
			}
		}
		m := &spi.CallMeta{Transport: "grpc", Operation: info.FullMethod, Metadata: fields, TraceParent: fields["traceparent"], IdempotencyKey: fields["idempotency-key"]}
		m.Principal, m.HasPrincipal = contract.PrincipalFromContext(ctx)
		call := spi.Chain(func(ctx context.Context, _ *spi.CallMeta, v any) (any, error) { return handler(ctx, v) }, mws...)
		return call(ctx, m, req)
	}
}

func WithUnaryInterceptors(its ...grpc.UnaryServerInterceptor) Option {
	return func(c *config) error {
		for _, it := range its {
			if it == nil {
				return errors.New("grpctransport: nil interceptor")
			}
			c.interceptors = append(c.interceptors, it)
		}
		return nil
	}
}

func WithRegister(fn func(*grpc.Server)) Option {
	return func(c *config) error {
		if fn == nil {
			return errors.New("grpctransport: register func must not be nil")
		}
		c.register = fn
		return nil
	}
}

// Transport implements host.Transport for gRPC ingress traffic.
type Transport struct {
	cfg      config
	server   *grpc.Server
	mu       sync.Mutex
	listener net.Listener
}

// New constructs a validated gRPC Transport.
func New(opts ...Option) (*Transport, error) {
	cfg := config{
		name:     defaultName,
		addr:     defaultAddr,
		logger:   slog.Default(),
		policies: make(map[string]MethodPolicy),
	}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("grpctransport: nil option")
		}
		if err := opt(&cfg); err != nil {
			return nil, err
		}
	}

	for method, policy := range cfg.policies {
		if policy.Policy != contract.PolicyPublic && cfg.verifier == nil {
			return nil, fmt.Errorf("grpctransport: protected method %s requires verifier", method)
		}
	}

	policies := maps.Clone(cfg.policies)
	chain := make([]grpc.UnaryServerInterceptor, 0, len(cfg.interceptors)+3)
	chain = append(chain,
		recoveryInterceptor(cfg.logger),
		authInterceptor(policies, cfg.verifier, cfg.errorMapper),
		errorMappingInterceptor(cfg.errorMapper),
	)
	chain = append(chain, cfg.interceptors...)

	streamChain := []grpc.StreamServerInterceptor{
		streamRecoveryInterceptor(cfg.logger),
		streamAuthInterceptor(policies, cfg.verifier, cfg.errorMapper),
		streamErrorMappingInterceptor(cfg.errorMapper),
	}

	sOpts := append([]grpc.ServerOption{
		grpc.ChainUnaryInterceptor(chain...),
		grpc.ChainStreamInterceptor(streamChain...),
	}, cfg.serverOpts...)
	srv := grpc.NewServer(sOpts...)
	if cfg.register != nil {
		cfg.register(srv)
	}
	return &Transport{cfg: cfg, server: srv, listener: cfg.listener}, nil
}

func (t *Transport) Name() string             { return t.cfg.name }
func (t *Transport) Role() host.TransportRole { return host.RoleEntry }
func (t *Transport) Server() *grpc.Server     { return t.server }

func (t *Transport) Bind(ctx context.Context) (host.EndpointAddr, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.listener == nil {
		lc := net.ListenConfig{}
		l, err := lc.Listen(ctx, "tcp", t.cfg.addr)
		if err != nil {
			return host.EndpointAddr{}, fmt.Errorf("grpctransport: listen %s: %w", t.cfg.addr, err)
		}
		t.listener = l
	}
	return host.EndpointAddr{Protocol: "grpc", Addr: t.listener.Addr().String()}, nil
}

func (t *Transport) Serve(_ context.Context) error {
	t.mu.Lock()
	l := t.listener
	t.mu.Unlock()
	if l == nil {
		return errors.New("grpctransport: Serve called before Bind")
	}
	if err := t.server.Serve(l); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return fmt.Errorf("grpctransport: serve: %w", err)
	}
	return nil
}

func (t *Transport) Drain(ctx context.Context) error {
	done := make(chan struct{})
	go func() {
		t.server.GracefulStop()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		t.server.Stop()
		<-done
		return fmt.Errorf("grpctransport: drain deadline exceeded, forced stop: %w", ctx.Err())
	}
}

// ToGRPCStatus converts any error into a sanitized gRPC *status.Status.
func ToGRPCStatus(err error, mapper contract.ErrorMapper) *status.Status {
	if err == nil {
		return status.New(codes.OK, "")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return status.New(codes.DeadlineExceeded, "deadline exceeded")
	}
	if errors.Is(err, context.Canceled) {
		return status.New(codes.Canceled, "request canceled")
	}
	ce, _ := contract.ResolveError(err, mapper)
	msg := ce.Message()
	if !ce.Kind().Public() {
		msg = internalErrorMessage
	}
	return status.New(kindToCode(ce.Kind()), msg)
}

// FromGRPCError converts a gRPC status error back into a *contract.Error.
func FromGRPCError(err error) *contract.Error {
	if err == nil {
		return nil
	}
	st, ok := status.FromError(err)
	if !ok {
		return contract.NewError(contract.KindInternal, "INTERNAL_ERROR", internalErrorMessage).WithCause(err)
	}
	kind := codeToKind(st.Code())
	msg := st.Message()
	if !kind.Public() {
		msg = internalErrorMessage
	}
	return contract.NewError(kind, kind.DefaultCode(), msg).WithCause(err)
}

func kindToCode(k contract.ErrorKind) codes.Code {
	switch k.GRPCCode() {
	case "INVALID_ARGUMENT":
		return codes.InvalidArgument
	case "UNAUTHENTICATED":
		return codes.Unauthenticated
	case "PERMISSION_DENIED":
		return codes.PermissionDenied
	case "NOT_FOUND":
		return codes.NotFound
	case "ALREADY_EXISTS":
		return codes.AlreadyExists
	case "RESOURCE_EXHAUSTED":
		return codes.ResourceExhausted
	case "INTERNAL":
		return codes.Internal
	case "UNAVAILABLE":
		return codes.Unavailable
	default:
		return codes.Unknown
	}
}

func codeToKind(c codes.Code) contract.ErrorKind {
	switch c {
	case codes.InvalidArgument:
		return contract.KindInvalidArgument
	case codes.Unauthenticated:
		return contract.KindUnauthenticated
	case codes.PermissionDenied:
		return contract.KindForbidden
	case codes.NotFound:
		return contract.KindNotFound
	case codes.AlreadyExists:
		return contract.KindConflict
	case codes.ResourceExhausted:
		return contract.KindRateLimited
	case codes.Internal:
		return contract.KindInternal
	case codes.Unavailable, codes.DeadlineExceeded:
		return contract.KindUnavailable
	default:
		return contract.KindUnknown
	}
}

func recoveryInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
		defer func() {
			if rec := recover(); rec != nil {
				logger.ErrorContext(ctx, "grpc handler panic",
					"method", info.FullMethod, "panic", rec, "stack", string(debug.Stack()))
				err = status.Error(codes.Internal, internalErrorMessage)
			}
		}()
		return handler(ctx, req)
	}
}

func mapGRPCError(err error, mapper contract.ErrorMapper) error {
	if st, isStatus := status.FromError(err); isStatus {
		switch st.Code() {
		case codes.Internal, codes.Unknown, codes.DataLoss:
			return status.Error(st.Code(), internalErrorMessage)
		}
		return err
	}
	return ToGRPCStatus(err, mapper).Err()
}

func authInterceptor(policies map[string]MethodPolicy, verifier Verifier, mapper contract.ErrorMapper) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		ctx = contract.ClearPrincipal(ctx)
		policy, ok := policies[info.FullMethod]
		if !ok || policy.Policy == contract.PolicyUnset {
			return nil, status.Error(codes.PermissionDenied, "auth policy unset")
		}
		if policy.Policy == contract.PolicyPublic {
			return handler(ctx, req)
		}
		if verifier == nil {
			return nil, status.Error(codes.Unauthenticated, "auth verifier not configured")
		}
		md, _ := metadata.FromIncomingContext(ctx)
		p, err := verifier(ctx, md)
		if err != nil {
			return nil, ToGRPCStatus(err, mapper).Err()
		}
		if policy.Policy == contract.PolicyRequirePerm && !p.HasPerm(policy.Perm) {
			return nil, status.Error(codes.PermissionDenied, "permission denied")
		}
		return handler(contract.ContextWithPrincipal(ctx, p), req)
	}
}

func errorMappingInterceptor(mapper contract.ErrorMapper) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		resp, err := handler(ctx, req)
		if err == nil {
			return resp, nil
		}
		return nil, mapGRPCError(err, mapper)
	}
}

type wrappedServerStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (w wrappedServerStream) Context() context.Context { return w.ctx }

func streamRecoveryInterceptor(logger *slog.Logger) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) (err error) {
		defer func() {
			if rec := recover(); rec != nil {
				logger.ErrorContext(ss.Context(), "grpc stream handler panic",
					"method", info.FullMethod, "panic", rec, "stack", string(debug.Stack()))
				err = status.Error(codes.Internal, internalErrorMessage)
			}
		}()
		return handler(srv, ss)
	}
}

func streamAuthInterceptor(policies map[string]MethodPolicy, verifier Verifier, mapper contract.ErrorMapper) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx := contract.ClearPrincipal(ss.Context())
		policy, ok := policies[info.FullMethod]
		if !ok || policy.Policy == contract.PolicyUnset {
			return status.Error(codes.PermissionDenied, "auth policy unset")
		}
		if policy.Policy == contract.PolicyPublic {
			return handler(srv, wrappedServerStream{ServerStream: ss, ctx: ctx})
		}
		if verifier == nil {
			return status.Error(codes.Unauthenticated, "auth verifier not configured")
		}
		md, _ := metadata.FromIncomingContext(ctx)
		p, err := verifier(ctx, md)
		if err != nil {
			return ToGRPCStatus(err, mapper).Err()
		}
		if policy.Policy == contract.PolicyRequirePerm && !p.HasPerm(policy.Perm) {
			return status.Error(codes.PermissionDenied, "permission denied")
		}
		return handler(srv, wrappedServerStream{ServerStream: ss, ctx: contract.ContextWithPrincipal(ctx, p)})
	}
}

func streamErrorMappingInterceptor(mapper contract.ErrorMapper) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		err := handler(srv, ss)
		if err == nil {
			return nil
		}
		return mapGRPCError(err, mapper)
	}
}
