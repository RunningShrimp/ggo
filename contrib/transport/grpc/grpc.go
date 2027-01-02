// Package grpctransport adapts google.golang.org/grpc to core/host.Transport
// (RoleEntry) with bidirectional contract.Error mapping, fail-closed auth
// policy enforcement, and panic recovery.
package grpctransport

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"sync"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

const (
	defaultName             = "grpc"
	defaultAddr             = "127.0.0.1:9090"
	internalErrorMessage    = "internal server error"
	unavailableErrorMessage = "service unavailable"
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

// AuthenticatorAdapter adapts a transport-neutral contract.Authenticator into a gRPC Verifier.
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
	name               string
	addr               string
	listener           net.Listener
	logger             *slog.Logger
	verifier           Verifier
	policies           map[string]MethodPolicy
	errorMapper        contract.ErrorMapper
	serverOpts         []grpc.ServerOption
	interceptors       []grpc.UnaryServerInterceptor
	streamInterceptors []grpc.StreamServerInterceptor
	register           func(*grpc.Server)
}

// WithName sets the transport component name reported to host.Host.
func WithName(name string) Option {
	return contract.CheckedOption(name != "", "grpctransport: name must be non-empty", func(c *config) {
		c.name = name
	})
}

// WithAddr sets the TCP listen address used when Bind creates a listener.
func WithAddr(addr string) Option {
	return contract.CheckedOption(addr != "", "grpctransport: addr must be non-empty", func(c *config) {
		c.addr = addr
	})
}

// WithListener supplies a pre-bound net.Listener (such as bufconn in tests).
func WithListener(l net.Listener) Option {
	return contract.CheckedOption(l != nil, "grpctransport: listener must not be nil", func(c *config) {
		c.listener = l
	})
}

// WithLogger sets the structured logger used for panic recovery and auth warnings.
func WithLogger(l *slog.Logger) Option {
	return contract.CheckedOption(l != nil, "grpctransport: logger must not be nil", func(c *config) {
		c.logger = l
	})
}

// WithVerifier sets the gRPC metadata authenticator required for protected methods.
func WithVerifier(v Verifier) Option {
	return contract.CheckedOption(v != nil, "grpctransport: verifier must not be nil", func(c *config) {
		c.verifier = v
	})
}

// WithMethodPolicy registers an explicit authentication policy for fullMethod.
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

// WithErrorMapper sets a custom domain-to-contract.Error mapper.
func WithErrorMapper(mapper contract.ErrorMapper) Option {
	return contract.CheckedOption(mapper != nil, "grpctransport: error mapper must not be nil", func(c *config) {
		c.errorMapper = mapper
	})
}

// WithServerOptions appends native gRPC server options.
func WithServerOptions(opts ...grpc.ServerOption) Option {
	return func(c *config) error {
		for _, opt := range opts {
			if opt == nil {
				return errors.New("grpctransport: nil server option")
			}
		}
		c.serverOpts = append(c.serverOpts, opts...)
		return nil
	}
}

func isSensitiveHeader(k string) bool {
	switch k {
	case "authorization", "cookie", "proxy-authorization", "x-api-key":
		return true
	default:
		return false
	}
}

func callMetaFromContext(ctx context.Context, fullMethod string) *spi.CallMeta {
	md, _ := metadata.FromIncomingContext(ctx)
	fields := make(map[string]string, len(md))
	for k, v := range md {
		lk := strings.ToLower(k)
		if len(v) > 0 && !strings.HasPrefix(lk, ":") && !isSensitiveHeader(lk) {
			fields[lk] = v[0]
		}
	}
	m := &spi.CallMeta{
		Transport:      "grpc",
		Operation:      fullMethod,
		Metadata:       fields,
		TraceParent:    fields["traceparent"],
		IdempotencyKey: fields["idempotency-key"],
	}
	m.Principal, m.HasPrincipal = contract.PrincipalFromContext(ctx)
	return m
}

// UnaryInvokerMiddleware adapts SPI middleware to a gRPC unary server interceptor.
func UnaryInvokerMiddleware(mws ...spi.Middleware) grpc.UnaryServerInterceptor {
	mws = slices.Clone(mws)
	for _, mw := range mws {
		if mw == nil {
			return nil
		}
	}
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		m := callMetaFromContext(ctx, info.FullMethod)
		call := spi.Chain(func(ctx context.Context, _ *spi.CallMeta, v any) (any, error) { return handler(ctx, v) }, mws...)
		return call(ctx, m, req)
	}
}

// StreamInvokerMiddleware adapts SPI middleware to a gRPC stream server interceptor.
func StreamInvokerMiddleware(mws ...spi.Middleware) grpc.StreamServerInterceptor {
	mws = slices.Clone(mws)
	for _, mw := range mws {
		if mw == nil {
			return nil
		}
	}
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx := ss.Context()
		m := callMetaFromContext(ctx, info.FullMethod)
		call := spi.Chain(func(ctx context.Context, _ *spi.CallMeta, v any) (any, error) {
			stream := ss
			if ws, ok := v.(grpc.ServerStream); ok && !contract.IsNil(ws) {
				stream = ws
			}
			if stream.Context() != ctx {
				stream = wrappedServerStream{ServerStream: stream, ctx: ctx}
			}
			return nil, handler(srv, stream)
		}, mws...)
		_, err := call(ctx, m, ss)
		return err
	}
}

// WithUnaryInterceptors appends unary server interceptors after recovery, auth, and error mapping.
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

// WithStreamInterceptors appends stream server interceptors after recovery, auth, and error mapping.
func WithStreamInterceptors(its ...grpc.StreamServerInterceptor) Option {
	return func(c *config) error {
		for _, it := range its {
			if it == nil {
				return errors.New("grpctransport: nil stream interceptor")
			}
			c.streamInterceptors = append(c.streamInterceptors, it)
		}
		return nil
	}
}

func validateNoSingularInterceptor(opts []grpc.ServerOption) (err error) {
	if len(opts) == 0 {
		return nil
	}
	defer func() {
		if rec := recover(); rec != nil {
			err = errors.New("grpctransport: use WithUnaryInterceptors/WithStreamInterceptors " +
				"instead of singular grpc interceptors")
		}
	}()
	probe := append([]grpc.ServerOption{
		grpc.UnaryInterceptor(func(
			ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler,
		) (any, error) {
			return handler(ctx, req)
		}),
		grpc.StreamInterceptor(func(
			srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, handler grpc.StreamHandler,
		) error {
			return handler(srv, ss)
		}),
	}, opts...)
	s := grpc.NewServer(probe...)
	s.Stop()
	return nil
}

// WithRegister registers gRPC services on the constructed server.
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
	served   bool
}

// New constructs a validated gRPC Transport.
func New(opts ...Option) (*Transport, error) {
	cfg := config{
		name:     defaultName,
		addr:     defaultAddr,
		logger:   slog.Default(),
		policies: make(map[string]MethodPolicy),
	}
	if err := contract.ApplyOptions(&cfg, opts, "grpctransport: nil option"); err != nil {
		return nil, err
	}

	for method, policy := range cfg.policies {
		if policy.Policy != contract.PolicyPublic && cfg.verifier == nil {
			return nil, fmt.Errorf("grpctransport: protected method %s requires verifier", method)
		}
	}
	if err := validateNoSingularInterceptor(cfg.serverOpts); err != nil {
		return nil, err
	}

	policies := maps.Clone(cfg.policies)
	chain := make([]grpc.UnaryServerInterceptor, 0, len(cfg.interceptors)+3)
	chain = append(chain,
		recoveryInterceptor(cfg.logger),
		authInterceptor(policies, cfg.verifier, cfg.errorMapper, cfg.logger),
		errorMappingInterceptor(cfg.errorMapper),
	)
	chain = append(chain, cfg.interceptors...)

	streamChain := make([]grpc.StreamServerInterceptor, 0, len(cfg.streamInterceptors)+3)
	streamChain = append(streamChain,
		streamRecoveryInterceptor(cfg.logger),
		streamAuthInterceptor(policies, cfg.verifier, cfg.errorMapper, cfg.logger),
		streamErrorMappingInterceptor(cfg.errorMapper),
	)
	streamChain = append(streamChain, cfg.streamInterceptors...)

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

// Name returns the configured transport name.
func (t *Transport) Name() string { return t.cfg.name }

// Role returns host.RoleEntry for ingress gRPC servers.
func (t *Transport) Role() host.TransportRole { return host.RoleEntry }

// Server returns the underlying *grpc.Server.
func (t *Transport) Server() *grpc.Server { return t.server }

// Bind acquires the TCP listener if not already provided and returns its endpoint address.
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

// Serve serves gRPC requests on the bound listener until stopped.
func (t *Transport) Serve(_ context.Context) error {
	t.mu.Lock()
	l := t.listener
	if l == nil {
		t.mu.Unlock()
		return errors.New("grpctransport: Serve called before Bind")
	}
	t.served = true
	t.mu.Unlock()
	if err := t.server.Serve(l); err != nil && !errors.Is(err, grpc.ErrServerStopped) {
		return fmt.Errorf("grpctransport: serve: %w", err)
	}
	return nil
}

// Drain gracefully stops the gRPC server within ctx or forces Stop on deadline expiry.
func (t *Transport) Drain(ctx context.Context) error {
	t.mu.Lock()
	l, served := t.listener, t.served
	if !served {
		t.listener = nil
	}
	t.mu.Unlock()
	if !served && l != nil {
		if err := l.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			return fmt.Errorf("grpctransport: close listener: %w", err)
		}
		return nil
	}
	var drainWG sync.WaitGroup
	done := make(chan struct{})
	drainWG.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				t.cfg.logger.ErrorContext(ctx, "grpc graceful stop panicked", "panic", r)
			}
			close(done)
		}()
		t.server.GracefulStop()
	})
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		t.server.Stop()
		<-done
		return fmt.Errorf("grpctransport: drain deadline exceeded, forced stop: %w", ctx.Err())
	}
}

// ToGRPCStatus converts any error into a sanitized gRPC *status.Status with
// structured code, hint, and field violations encoded in status details for public errors.
func ToGRPCStatus(err error, mapper contract.ErrorMapper) *status.Status {
	if err == nil {
		return status.New(codes.OK, "")
	}
	ce, httpStatus := contract.ResolveError(err, mapper)
	if httpStatus == http.StatusGatewayTimeout && ce.Code() == "GATEWAY_TIMEOUT" {
		return status.New(codes.DeadlineExceeded, "deadline exceeded")
	}
	if httpStatus == 499 && ce.Code() == "REQUEST_CANCELED" {
		return status.New(codes.Canceled, "request canceled")
	}
	if ce.Kind() == contract.KindUnavailable {
		return status.New(codes.Unavailable, unavailableErrorMessage)
	}
	if !ce.Kind().Public() {
		return status.New(kindToCode(ce.Kind()), internalErrorMessage)
	}
	st := status.New(kindToCode(ce.Kind()), ce.Message())
	fields := make([]any, 0, len(ce.Fields()))
	for _, v := range ce.Fields() {
		fields = append(fields, map[string]any{"field": v.Field, "rule": v.Rule, "message": v.Message})
	}
	detail, detailErr := structpb.NewStruct(map[string]any{"code": ce.Code(), "hint": ce.Hint(), "fields": fields})
	if detailErr == nil {
		if withDetails, attachErr := st.WithDetails(detail); attachErr == nil {
			st = withDetails
		}
	}
	return st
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
	if st.Code() == codes.Canceled {
		msg := cmp.Or(st.Message(), "request canceled")
		return contract.NewError(contract.KindUnknown, "REQUEST_CANCELED", msg).WithCause(err)
	}
	if st.Code() == codes.DeadlineExceeded {
		msg := cmp.Or(st.Message(), "deadline exceeded")
		return contract.NewError(contract.KindUnavailable, "GATEWAY_TIMEOUT", msg).WithCause(err)
	}
	kind := codeToKind(st.Code())
	msg := st.Message()
	if kind == contract.KindUnavailable {
		return contract.NewError(kind, kind.DefaultCode(), unavailableErrorMessage).WithCause(err)
	}
	if !kind.Public() {
		return contract.NewError(kind, kind.DefaultCode(), internalErrorMessage).WithCause(err)
	}
	for _, d := range st.Details() {
		pb, ok := d.(*structpb.Struct)
		if !ok {
			continue
		}
		var info struct {
			Code   string
			Hint   string
			Fields []contract.FieldViolation
		}
		raw, marshalErr := pb.MarshalJSON()
		if marshalErr == nil && json.Unmarshal(raw, &info) == nil && info.Code != "" {
			return contract.NewError(kind, info.Code, msg).
				WithHint(info.Hint).
				WithViolations(info.Fields...).
				WithCause(err)
		}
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
	case codes.Canceled:
		return contract.KindUnknown
	default:
		return contract.KindUnknown
	}
}

func recoveryInterceptor(logger *slog.Logger) grpc.UnaryServerInterceptor {
	return func(
		ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler,
	) (resp any, err error) {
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
	if mapper == nil {
		if _, isCE := errors.AsType[*contract.Error](err); !isCE {
			if direct, ok := err.(interface{ GRPCStatus() *status.Status }); ok {
				st := direct.GRPCStatus()
				if st != nil {
					switch st.Code() {
					case codes.Internal, codes.Unknown, codes.DataLoss:
						return status.Error(st.Code(), internalErrorMessage)
					case codes.Unavailable:
						return status.Error(codes.Unavailable, unavailableErrorMessage)
					case codes.DeadlineExceeded:
						return status.Error(codes.DeadlineExceeded, "deadline exceeded")
					case codes.Canceled:
						return status.Error(codes.Canceled, "request canceled")
					default:
						return err
					}
				}
			}
		}
	}
	return ToGRPCStatus(err, mapper).Err()
}

func authError(
	ctx context.Context, logger *slog.Logger, method string, err error, mapper contract.ErrorMapper,
) error {
	if logger != nil {
		logger.WarnContext(ctx, "grpc auth verification failed", "method", method, "error", err)
	}
	ce, httpStatus := contract.ResolveError(err, mapper)
	if httpStatus == http.StatusGatewayTimeout && ce.Code() == "GATEWAY_TIMEOUT" {
		return status.Error(codes.DeadlineExceeded, "deadline exceeded")
	}
	if httpStatus == 499 && ce.Code() == "REQUEST_CANCELED" {
		return status.Error(codes.Canceled, "request canceled")
	}
	if ce.Kind() == contract.KindUnavailable {
		return status.Error(codes.Unavailable, unavailableErrorMessage)
	}
	return status.Error(codes.Unauthenticated, "authentication required")
}

func authInterceptor(
	policies map[string]MethodPolicy, verifier Verifier, mapper contract.ErrorMapper, logger *slog.Logger,
) grpc.UnaryServerInterceptor {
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
			return nil, authError(ctx, logger, info.FullMethod, err, mapper)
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

// Context returns the wrapped stream context.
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

func streamAuthInterceptor(
	policies map[string]MethodPolicy, verifier Verifier, mapper contract.ErrorMapper, logger *slog.Logger,
) grpc.StreamServerInterceptor {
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
			return authError(ctx, logger, info.FullMethod, err, mapper)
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
