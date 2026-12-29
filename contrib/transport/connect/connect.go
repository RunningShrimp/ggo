// Package connecttransport mounts Connect procedures on an httpx server.
package connecttransport

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"reflect"
	"runtime/debug"
	"strings"

	"connectrpc.com/connect"
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
)

type ProcedurePolicy struct {
	Policy contract.AuthPolicy
	Perm   string
}
type ValidatorFunc func(context.Context, any) error
type config struct {
	auth       contract.Authenticator
	policies   map[string]ProcedurePolicy
	middleware []spi.Middleware
	mapper     contract.ErrorMapper
	validate   ValidatorFunc
	max        int64
	options    []connect.HandlerOption
	log        *slog.Logger
}
type Adapter struct{ config }
type Option func(*config) error

func set(ok bool, f func(*config)) Option {
	return func(c *config) error {
		if !ok {
			return errors.New("connect: invalid option")
		}
		f(c)
		return nil
	}
}
func WithAuthenticator(a contract.Authenticator) Option {
	return set(!contract.IsNil(a), func(c *config) { c.auth = a })
}
func WithProcedurePolicy(procedure string, policy ProcedurePolicy) Option {
	return func(c *config) error {
		_, dup := c.policies[procedure]
		if dup || !strings.HasPrefix(procedure, "/") || strings.Count(procedure, "/") != 2 || strings.HasSuffix(procedure, "/") || policy.Policy == contract.PolicyUnset || policy.Policy > contract.PolicyRequirePerm || (policy.Policy == contract.PolicyRequirePerm && strings.TrimSpace(policy.Perm) == "") {
			return errors.New("connect: invalid or duplicate procedure policy")
		}
		c.policies[procedure] = policy
		return nil
	}
}
func WithMiddleware(mws ...spi.Middleware) Option {
	for _, m := range mws {
		if m == nil {
			return set(false, nil)
		}
	}
	return set(true, func(c *config) { c.middleware = append(c.middleware, mws...) })
}
func WithErrorMapper(m contract.ErrorMapper) Option {
	return set(m != nil, func(c *config) { c.mapper = m })
}
func WithValidator(f ValidatorFunc) Option { return set(f != nil, func(c *config) { c.validate = f }) }
func WithMaxRecvBytes(n int64) Option {
	return set(n > 0 && n <= math.MaxInt-5, func(c *config) { c.max = n })
}
func WithHandlerOptions(opts ...connect.HandlerOption) Option {
	for _, o := range opts {
		if contract.IsNil(o) {
			return set(false, nil)
		}
	}
	return set(true, func(c *config) { c.options = append(c.options, opts...) })
}
func WithLogger(l *slog.Logger) Option { return set(l != nil, func(c *config) { c.log = l }) }

func New(opts ...Option) (*Adapter, error) {
	a := &Adapter{config{policies: make(map[string]ProcedurePolicy), max: 4 << 20, log: slog.Default()}}
	for _, o := range opts {
		if o == nil {
			return nil, errors.New("connect: nil option")
		}
		if err := o(&a.config); err != nil {
			return nil, err
		}
	}
	for _, p := range a.policies {
		if p.Policy != contract.PolicyPublic && a.auth == nil {
			return nil, errors.New("connect: protected procedure requires authenticator")
		}
	}
	return a, nil
}

func (*Adapter) Name() string { return "connect" }
func (a *Adapter) HandlerOptions() []connect.HandlerOption {
	opts := append([]connect.HandlerOption{connect.WithInterceptors(interceptor{a})}, a.options...)
	return append(opts, connect.WithReadMaxBytes(int(a.max)))
}

func isSensitiveHeader(k string) bool {
	switch k {
	case "authorization", "cookie", "proxy-authorization", "x-api-key", "baggage":
		return true
	default:
		return false
	}
}

type tlsStateKey struct{}

// checkedProcedure prevents repeat authentication when the mount and the
// Connect interceptor checked the same procedure with the same policy table.
type checkedProcedure struct {
	adapter   *Adapter
	procedure string
}

func (a *Adapter) resolveProcedure(pattern, path string) string {
	if _, ok := a.policies[path]; ok {
		return path
	}
	// Allow http.StripPrefix sub-prefix mounts (e.g. /rpc/pkg.Svc/Method -> /pkg.Svc/Method)
	// without matching unknown 2-slash procedures under a direct service mount.
	if prefix := strings.TrimSuffix(pattern, "/"); prefix != "" &&
		strings.Count(path, "/") > 2 && strings.HasPrefix(path, prefix+"/") {
		return strings.TrimPrefix(path, prefix)
	}
	return path
}

func (a *Adapter) authorize(ctx context.Context, procedure string, h http.Header, addr string, state *tls.ConnectionState) (context.Context, error) {
	marker := checkedProcedure{a, procedure}
	if ctx.Value(marker) == true {
		return ctx, nil
	}
	policy, ok := a.policies[procedure]
	if !ok {
		return ctx, contract.NewError(contract.KindForbidden, "", "procedure denied")
	}
	ctx = contract.ClearPrincipal(ctx)
	if policy.Policy != contract.PolicyPublic {
		cred := contract.Credentials{Metadata: make(map[string][]string, len(h)), RemoteAddr: addr, TLS: state}
		for key, values := range h {
			k := strings.ToLower(key)
			cred.Metadata[k] = append(cred.Metadata[k], values...)
		}
		if scheme, token, ok := strings.Cut(cred.Get("authorization"), " "); ok && scheme != "" {
			cred.Scheme, cred.Token = strings.ToLower(scheme), strings.TrimSpace(token)
		}
		p, err := a.auth.Authenticate(ctx, cred)
		if err != nil {
			if _, isContract := errors.AsType[*contract.Error](err); isContract ||
				errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
				return ctx, err
			}
			a.log.WarnContext(ctx, "connect: auth verifier error", "procedure", procedure, "error", err)
			return ctx, contract.NewError(contract.KindUnauthenticated, "UNAUTHENTICATED", "authentication required")
		}
		if policy.Policy == contract.PolicyRequirePerm && !p.HasPerm(policy.Perm) {
			return ctx, contract.NewError(contract.KindForbidden, "", "permission denied")
		}
		ctx = contract.ContextWithPrincipal(ctx, p)
	}
	return context.WithValue(ctx, marker, true), nil
}

// Connect checks http.Flusher directly. ResponseController reaches the
// underlying writer through middleware that only implements Unwrap.
type streamingWriter struct{ http.ResponseWriter }

func (w streamingWriter) Flush()                      { _ = http.NewResponseController(w.ResponseWriter).Flush() }
func (w streamingWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func isStreamingContentType(ct string) bool {
	ct = strings.ToLower(ct)
	return strings.HasPrefix(ct, "application/connect+") || strings.HasPrefix(ct, "application/grpc")
}

func (a *Adapter) Mount(srv *httpx.Server, pattern string, h http.Handler, opts ...httpx.EndpointOption) error {
	if srv == nil || contract.IsNil(h) || !strings.HasPrefix(pattern, "/") || !strings.HasSuffix(pattern, "/") {
		return errors.New("connect: invalid mount")
	}
	writer := connect.NewErrorWriter()
	// Guard the HTTP boundary too, even when a caller omitted HandlerOptions.
	guard := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		procedure := a.resolveProcedure(pattern, r.URL.Path)
		baseCtx := r.Context()
		if r.TLS != nil {
			baseCtx = context.WithValue(baseCtx, tlsStateKey{}, r.TLS)
		}
		ctx, err := a.authorize(baseCtx, procedure, r.Header, r.RemoteAddr, r.TLS)
		if err != nil {
			if !writer.IsSupported(r) {
				switch ToConnectError(err, a.mapper).Code() {
				case connect.CodeUnauthenticated:
					w.WriteHeader(http.StatusUnauthorized)
				case connect.CodeDeadlineExceeded:
					w.WriteHeader(http.StatusGatewayTimeout)
				case connect.CodeCanceled:
					w.WriteHeader(499)
				case connect.CodeUnavailable:
					w.WriteHeader(http.StatusServiceUnavailable)
				default:
					w.WriteHeader(http.StatusForbidden)
				}
				return
			}
			if e := writer.Write(w, r, ToConnectError(err, a.mapper)); e != nil {
				a.log.WarnContext(ctx, "connect: failed to write rejection", "error", e)
			}
			return
		}
		if p, ok := contract.PrincipalFromContext(ctx); ok {
			httpx.RecordPrincipal(ctx, p)
		}
		// Cap non-streaming bodies to a.max+5 without capping total multi-message streams.
		if r.Body != nil && r.Body != http.NoBody && !isStreamingContentType(r.Header.Get("Content-Type")) {
			r.Body = http.MaxBytesReader(w, r.Body, a.max+5)
		}
		h.ServeHTTP(streamingWriter{w}, r.WithContext(ctx))
	})
	srv.Mount(pattern, guard, append([]httpx.EndpointOption{
		httpx.Public(), httpx.MaxBodyBytes(0), httpx.WithoutServerMiddleware(),
	}, opts...)...)
	return nil
}

type interceptor struct{ a *Adapter }

func (i interceptor) invoke(ctx context.Context, op string, h http.Header, peer connect.Peer, msg any, base spi.Invoker) (resp any, err error) {
	defer func() {
		if rec := recover(); rec != nil {
			i.a.log.ErrorContext(ctx, "connect handler panic",
				"procedure", op, "panic", rec, "stack", string(debug.Stack()))
			resp = nil
			err = connect.NewError(connect.CodeInternal, errors.New("internal server error"))
		}
	}()
	if ctx.Value(checkedProcedure{i.a, op}) != true {
		tlsState, _ := ctx.Value(tlsStateKey{}).(*tls.ConnectionState)
		ctx, err = i.a.authorize(ctx, op, h, peer.Addr, tlsState)
		if err != nil {
			return nil, ToConnectError(err, i.a.mapper)
		}
		if p, ok := contract.PrincipalFromContext(ctx); ok {
			httpx.RecordPrincipal(ctx, p)
		}
	}
	m := &spi.CallMeta{
		Transport:      "connect",
		Operation:      op,
		Metadata:       make(map[string]string, len(h)),
		IdempotencyKey: h.Get("Idempotency-Key"),
		TraceParent:    h.Get("Traceparent"),
	}
	for k := range h {
		lk := strings.ToLower(k)
		if !strings.HasPrefix(lk, ":") && !isSensitiveHeader(lk) {
			m.Metadata[lk] = h.Get(k)
		}
	}
	m.Principal, m.HasPrincipal = contract.PrincipalFromContext(ctx)
	resp, err = spi.Chain(base, i.a.middleware...)(ctx, m, msg)
	if err != nil {
		return nil, ToConnectError(err, i.a.mapper)
	}
	return resp, nil
}
func (i interceptor) WrapUnary(next connect.UnaryFunc) connect.UnaryFunc {
	return func(ctx context.Context, r connect.AnyRequest) (connect.AnyResponse, error) {
		result, err := i.invoke(ctx, r.Spec().Procedure, r.Header(), r.Peer(), r.Any(), func(ctx context.Context, _ *spi.CallMeta, msg any) (any, error) {
			if i.a.validate != nil {
				if err := i.a.validate(ctx, msg); err != nil {
					return nil, err
				}
			}
			req, err := applyUnaryMsg(r, msg)
			if err != nil {
				return nil, err
			}
			return next(ctx, req)
		})
		if err != nil {
			return nil, err
		}
		out, ok := result.(connect.AnyResponse)
		if !ok || contract.IsNil(out) {
			return nil, ToConnectError(errors.New("connect: missing response"), nil)
		}
		return out, nil
	}
}

func applyUnaryMsg(r connect.AnyRequest, msg any) (connect.AnyRequest, error) {
	if replaced, ok := msg.(connect.AnyRequest); ok && !contract.IsNil(replaced) {
		return replaced, nil
	}
	rv := reflect.ValueOf(r)
	if rv.Kind() != reflect.Pointer || rv.IsNil() {
		return r, nil
	}
	dst := rv.Elem().FieldByName("Msg")
	if !dst.IsValid() || !dst.CanSet() {
		return r, nil
	}
	val := reflect.ValueOf(msg)
	if !val.IsValid() {
		if dst.Kind() == reflect.Pointer {
			dst.SetZero()
			return r, nil
		}
		return nil, errors.New("connect: middleware returned nil for non-pointer request")
	}
	if dst.Kind() == reflect.Pointer && val.Kind() == reflect.Pointer && val.Type().AssignableTo(dst.Type()) {
		if dst.Pointer() != val.Pointer() {
			dst.Set(val)
		}
		return r, nil
	}
	if val.Type().AssignableTo(dst.Type()) {
		dst.Set(val)
		return r, nil
	}
	return nil, errors.New("connect: middleware returned incompatible request type")
}
func (i interceptor) WrapStreamingClient(next connect.StreamingClientFunc) connect.StreamingClientFunc {
	return next
}
func (i interceptor) WrapStreamingHandler(next connect.StreamingHandlerFunc) connect.StreamingHandlerFunc {
	return func(ctx context.Context, c connect.StreamingHandlerConn) error {
		_, err := i.invoke(ctx, c.Spec().Procedure, c.RequestHeader(), c.Peer(), c, func(ctx context.Context, _ *spi.CallMeta, _ any) (any, error) {
			return nil, next(ctx, validatedStream{c, ctx, i.a.validate})
		})
		return err
	}
}

type validatedStream struct {
	connect.StreamingHandlerConn
	ctx      context.Context
	validate ValidatorFunc
}

func (s validatedStream) Receive(msg any) error {
	if err := s.StreamingHandlerConn.Receive(msg); err != nil {
		if connect.CodeOf(err) == connect.CodeResourceExhausted {
			return contract.NewError(contract.KindRateLimited, "MESSAGE_TOO_LARGE", "message too large")
		}
		return err
	}
	if s.validate != nil {
		return s.validate(s.ctx, msg)
	}
	return nil
}
