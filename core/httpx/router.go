package httpx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
)

const (
	defaultMaxBodyBytes int64 = 1 << 20
	defaultTimeout            = 30 * time.Second
)

// EndpointMeta exposes read-only compiled endpoint metadata for OpenAPI/tooling.
type EndpointMeta struct {
	Method     string
	Pattern    string
	Policy     contract.AuthPolicy
	Perm       string
	AuthScheme string
	ErrorSpecs []contract.ErrorSpec
	Fields     []FieldMeta
}

// Server implements host.Transport (RoleEntry) and http.Handler over Go 1.22+ ServeMux.
type Server struct {
	name           string
	addr           string
	logger         *slog.Logger
	maxBodyBytes   int64
	timeout        time.Duration
	docsEnabled    bool
	docsHandler    http.Handler
	respCodec      spi.ResponseCodec
	errCodec       spi.ErrorCodec
	errorMapper    contract.ErrorMapper
	traceExtractor spi.TraceExtractor
	verifier       contract.AuthVerifier
	namedAuth      map[string]contract.AuthVerifier
	preAuthMws     []Middleware
	postAuthMws    []Middleware
	endpoints      []*endpoint
	buildErrs      []error
	methods        map[string]struct{}
	mux            *http.ServeMux
	handler        http.Handler
	once           sync.Once
	buildErr       error
	mu             sync.Mutex
	ln             net.Listener
	srv            *http.Server
}

type Option func(*Server) error

func srvOpt(fn func(*Server) error) Option {
	return func(s *Server) error { return fn(s) }
}

func WithName(v string) Option {
	return srvOpt(func(s *Server) error {
		if v == "" {
			return errors.New("httpx: WithName requires non-empty name")
		}
		s.name = v
		return nil
	})
}
func WithAddr(v string) Option {
	return srvOpt(func(s *Server) error {
		if v == "" {
			return errors.New("httpx: WithAddr requires non-empty addr")
		}
		s.addr = v
		return nil
	})
}
func WithLogger(l *slog.Logger) Option {
	return srvOpt(func(s *Server) error {
		if l == nil {
			return errors.New("httpx: WithLogger requires non-nil logger")
		}
		s.logger = l
		return nil
	})
}
func WithMaxBodyBytes(n int64) Option {
	return srvOpt(func(s *Server) error {
		if n <= 0 {
			return errors.New("httpx: WithMaxBodyBytes must be positive")
		}
		s.maxBodyBytes = n
		return nil
	})
}
func WithTimeout(d time.Duration) Option {
	return srvOpt(func(s *Server) error {
		if d < time.Millisecond {
			return errors.New("httpx: WithTimeout must be >= 1ms")
		}
		s.timeout = d
		return nil
	})
}
func WithAuthVerifier(v contract.AuthVerifier) Option {
	return srvOpt(func(s *Server) error {
		if contract.IsNil(v) {
			return errors.New("httpx: WithAuthVerifier requires non-nil verifier")
		}
		if s.namedAuth != nil {
			return errors.New("httpx: WithAuthVerifier conflicts with WithAuthScheme")
		}
		s.verifier = v
		return nil
	})
}
func WithAuthScheme(scheme contract.AuthScheme, v contract.AuthVerifier) Option {
	return srvOpt(func(s *Server) error {
		if s.verifier != nil {
			return errors.New("httpx: WithAuthScheme conflicts with WithAuthVerifier")
		}
		if s.namedAuth == nil {
			s.namedAuth = map[string]contract.AuthVerifier{}
		}
		return contract.RegisterAuthScheme(s.namedAuth, scheme, v)
	})
}
func WithResponseCodec(c spi.ResponseCodec) Option {
	return srvOpt(func(s *Server) error {
		if contract.IsNil(c) {
			return errors.New("httpx: WithResponseCodec requires non-nil codec")
		}
		s.respCodec = c
		return nil
	})
}
func WithErrorCodec(c spi.ErrorCodec) Option {
	return srvOpt(func(s *Server) error {
		if contract.IsNil(c) {
			return errors.New("httpx: WithErrorCodec requires non-nil codec")
		}
		s.errCodec = c
		return nil
	})
}
func WithErrorMapper(m contract.ErrorMapper) Option {
	return srvOpt(func(s *Server) error { s.errorMapper = m; return nil })
}
func WithTraceExtractor(fn spi.TraceExtractor) Option {
	return srvOpt(func(s *Server) error { s.traceExtractor = fn; return nil })
}
func WithDocsEnabled(v bool) Option {
	return srvOpt(func(s *Server) error { s.docsEnabled = v; return nil })
}
func WithDocsHandler(h http.Handler) Option {
	return srvOpt(func(s *Server) error {
		if contract.IsNil(h) {
			return errors.New("httpx: WithDocsHandler requires non-nil handler")
		}
		s.docsHandler = h
		return nil
	})
}
func WithMiddleware(mws ...Middleware) Option {
	return srvOpt(func(s *Server) error { return appendMws(&s.preAuthMws, mws, "WithMiddleware") })
}
func WithPostAuthMiddleware(mws ...Middleware) Option {
	return srvOpt(func(s *Server) error { return appendMws(&s.postAuthMws, mws, "WithPostAuthMiddleware") })
}

func appendMws(dst *[]Middleware, mws []Middleware, label string) error {
	for _, mw := range mws {
		if mw == nil {
			return fmt.Errorf("httpx: %s received nil middleware", label)
		}
		*dst = append(*dst, mw)
	}
	return nil
}

func New(opts ...Option) (*Server, error) {
	s := &Server{
		name: "http", addr: ":8080", logger: slog.New(slog.DiscardHandler),
		maxBodyBytes: defaultMaxBodyBytes, timeout: defaultTimeout,
		respCodec: jsonResponseCodec{}, errCodec: jsonErrorCodec{},
		methods: map[string]struct{}{}, mux: http.NewServeMux(),
	}
	var errs []error
	for i, opt := range opts {
		if opt == nil {
			errs = append(errs, fmt.Errorf("httpx: option[%d] is nil", i))
			continue
		}
		if err := opt(s); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return s, nil
}

type EndpointOption func(*endpoint) error

func Public() EndpointOption {
	return func(e *endpoint) error { e.policy = contract.PolicyPublic; return nil }
}
func RequireAuth() EndpointOption {
	return func(e *endpoint) error { e.policy = contract.PolicyRequireAuth; return nil }
}
func RequirePerm(perm string) EndpointOption {
	return func(e *endpoint) error {
		if strings.TrimSpace(perm) == "" {
			return errors.New("httpx: RequirePerm requires non-empty permission")
		}
		e.policy, e.perm = contract.PolicyRequirePerm, perm
		return nil
	}
}
func UseAuthScheme(name string) EndpointOption {
	return func(e *endpoint) error {
		if strings.TrimSpace(name) == "" {
			return errors.New("httpx: UseAuthScheme requires non-empty name")
		}
		e.authScheme = name
		return nil
	}
}
func SuccessStatus(code int) EndpointOption {
	return func(e *endpoint) error {
		if code < 200 || code >= 300 {
			return fmt.Errorf("httpx: invalid success status %d", code)
		}
		e.status = code
		return nil
	}
}
func Timeout(d time.Duration) EndpointOption {
	return func(e *endpoint) error {
		if d < time.Millisecond {
			return errors.New("httpx: Timeout must be >= 1ms")
		}
		e.timeout = d
		return nil
	}
}
func Errors(specs ...contract.ErrorSpec) EndpointOption {
	return func(e *endpoint) error { e.errorSpecs = append(e.errorSpecs, specs...); return nil }
}

type Router interface {
	server() *Server
	fullPattern(string) string
	groupMws() []Middleware
	Raw(string, string, http.Handler, ...EndpointOption)
}

func (s *Server) server() *Server             { return s }
func (s *Server) fullPattern(p string) string { return p }
func (s *Server) groupMws() []Middleware      { return nil }

type Group struct {
	srv    *Server
	prefix string
	mws    []Middleware
}

func (s *Server) Group(prefix string, mws ...Middleware) *Group {
	var clean []Middleware
	if err := appendMws(&clean, mws, "Group"); err != nil {
		s.buildErrs = append(s.buildErrs, err)
	}
	return &Group{srv: s, prefix: prefix, mws: clean}
}

func (g *Group) Group(prefix string, mws ...Middleware) *Group {
	clean := slices.Clone(g.mws)
	if err := appendMws(&clean, mws, "Group"); err != nil {
		g.srv.buildErrs = append(g.srv.buildErrs, err)
	}
	return &Group{srv: g.srv, prefix: joinPath(g.prefix, prefix), mws: clean}
}

func (g *Group) server() *Server             { return g.srv }
func (g *Group) fullPattern(p string) string { return joinPath(g.prefix, p) }
func (g *Group) groupMws() []Middleware      { return g.mws }
func (g *Group) Raw(method, pattern string, h http.Handler, opts ...EndpointOption) {
	registerRaw(g, method, pattern, h, opts...)
}

func joinPath(prefix, p string) string {
	if prefix == "" || prefix == "/" {
		return p
	}
	if p == "" || p == "/" {
		return prefix
	}
	return strings.TrimRight(prefix, "/") + "/" + strings.TrimLeft(p, "/")
}

type endpoint struct {
	method, pattern, perm, authScheme string
	policy                            contract.AuthPolicy
	verifier                          contract.AuthVerifier
	status                            int
	timeout                           time.Duration
	errorSpecs                        []contract.ErrorSpec
	fields                            []FieldMeta
	groupMws                          []Middleware
	handler                           http.Handler
}

func (s *Server) applyEndpointOpts(ep *endpoint, opts []EndpointOption) {
	for _, opt := range opts {
		if opt == nil {
			s.buildErrs = append(s.buildErrs, fmt.Errorf("httpx: %s %s has nil endpoint option", ep.method, ep.pattern))
		} else if err := opt(ep); err != nil {
			s.buildErrs = append(s.buildErrs, fmt.Errorf("httpx: %s %s: %w", ep.method, ep.pattern, err))
		}
	}
}

func validMethod(m string) bool {
	return m != "" && strings.IndexFunc(m, func(r rune) bool { return r < 'A' || r > 'Z' }) == -1
}

func registerTyped[Req, Resp any](r Router, method, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
	s, full := r.server(), r.fullPattern(pattern)
	if fn == nil {
		s.buildErrs = append(s.buildErrs, fmt.Errorf("httpx: %s %s has nil handler", method, full))
		return
	}
	plan, err := compileBindPlan(reflect.TypeFor[Req](), reflect.TypeFor[Resp](), full)
	if err != nil {
		s.buildErrs = append(s.buildErrs, fmt.Errorf("httpx: %s %s: %w", method, full, err))
		return
	}
	ep := &endpoint{method: method, pattern: full, status: http.StatusOK, fields: plan.fields, groupMws: slices.Clone(r.groupMws())}
	if plan.respEmpty {
		ep.status = http.StatusNoContent
	}
	s.applyEndpointOpts(ep, opts)
	ep.handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var in Req
		if !plan.reqEmpty {
			if err := plan.bind(req, reflect.ValueOf(&in).Elem()); err != nil {
				s.handleErr(w, req, err)
				return
			}
		}
		d := s.timeout
		if ep.timeout > 0 {
			d = ep.timeout
		}
		ctx, cancel := context.WithTimeout(req.Context(), d)
		defer cancel()
		resp, err := fn(ctx, in)
		if err != nil {
			s.handleErr(w, req, err)
			return
		}
		if err := s.respCodec.Encode(w, req, ep.status, resp); err != nil {
			s.logger.ErrorContext(req.Context(), "encode response failed", "request_id", RequestIDFromContext(req.Context()), "err", err)
			if !isCommitted(w) {
				s.writeError(w, req, contract.NewError(contract.KindInternal, "", "internal server error"), http.StatusInternalServerError)
			}
		}
	})
	s.endpoints = append(s.endpoints, ep)
}

func Get[Req, Resp any](r Router, p string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
	registerTyped(r, http.MethodGet, p, fn, opts...)
}
func Post[Req, Resp any](r Router, p string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
	registerTyped(r, http.MethodPost, p, fn, opts...)
}
func Put[Req, Resp any](r Router, p string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
	registerTyped(r, http.MethodPut, p, fn, opts...)
}
func Patch[Req, Resp any](r Router, p string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
	registerTyped(r, http.MethodPatch, p, fn, opts...)
}
func Delete[Req, Resp any](r Router, p string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
	registerTyped(r, http.MethodDelete, p, fn, opts...)
}
func (s *Server) Raw(method, pattern string, h http.Handler, opts ...EndpointOption) {
	registerRaw(s, method, pattern, h, opts...)
}

func registerRaw(r Router, method, pattern string, h http.Handler, opts ...EndpointOption) {
	s, full := r.server(), r.fullPattern(pattern)
	if !validMethod(method) || contract.IsNil(h) {
		s.buildErrs = append(s.buildErrs, fmt.Errorf("httpx: invalid Raw route %q %s", method, full))
		return
	}
	ep := &endpoint{method: method, pattern: full, groupMws: slices.Clone(r.groupMws()), handler: h}
	s.applyEndpointOpts(ep, opts)
	if ep.timeout > 0 {
		inner := ep.handler
		ep.handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx, cancel := context.WithTimeout(req.Context(), ep.timeout)
			defer cancel()
			inner.ServeHTTP(w, req.WithContext(ctx))
		})
	}
	s.endpoints = append(s.endpoints, ep)
}

func (s *Server) Endpoints() []EndpointMeta {
	out := make([]EndpointMeta, len(s.endpoints))
	for i, ep := range s.endpoints {
		out[i] = EndpointMeta{ep.method, ep.pattern, ep.policy, ep.perm, ep.authScheme, slices.Clone(ep.errorSpecs), slices.Clone(ep.fields)}
	}
	return out
}

func (s *Server) Build() error {
	s.once.Do(func() { s.buildErr = s.build() })
	return s.buildErr
}

func safeHandle(mux *http.ServeMux, errs *[]error, seen map[string]bool, pat string, h http.Handler) {
	if seen[pat] {
		*errs = append(*errs, fmt.Errorf("httpx: duplicate route %q", pat))
		return
	}
	seen[pat] = true
	defer func() {
		if rec := recover(); rec != nil {
			*errs = append(*errs, fmt.Errorf("httpx: invalid route %q: %v", pat, rec))
		}
	}()
	mux.Handle(pat, h)
}

func (s *Server) build() error {
	errs, seen := slices.Clone(s.buildErrs), map[string]bool{}
	var hasHealthz, hasDocs, hasDocsTree bool
	for _, ep := range s.endpoints {
		hasHealthz = hasHealthz || (ep.method == http.MethodGet && ep.pattern == "/healthz")
		hasDocs = hasDocs || (ep.method == http.MethodGet && ep.pattern == "/docs")
		hasDocsTree = hasDocsTree || (ep.method == http.MethodGet && ep.pattern == "/docs/")
		if ep.policy == contract.PolicyUnset {
			errs = append(errs, fmt.Errorf("httpx: %s %s missing auth policy", ep.method, ep.pattern))
			continue
		}
		if err := s.bindVerifier(ep); err != nil {
			errs = append(errs, err)
			continue
		}
		s.methods[ep.method] = struct{}{}
		h := chainMiddleware(s.authGate(ep, chainMiddleware(ep.handler, s.postAuthMws)), ep.groupMws)
		safeHandle(s.mux, &errs, seen, ep.method+" "+ep.pattern, h)
	}
	if !hasHealthz {
		s.methods[http.MethodGet] = struct{}{}
		safeHandle(s.mux, &errs, seen, "GET /healthz", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		}))
	}
	if s.docsEnabled && s.docsHandler != nil {
		if !hasDocs {
			safeHandle(s.mux, &errs, seen, "GET /docs", s.docsHandler)
		}
		if !hasDocsTree {
			safeHandle(s.mux, &errs, seen, "GET /docs/", s.docsHandler)
		}
	}
	if err := errors.Join(errs...); err != nil {
		s.logger.Error("httpx build failed", "err", err)
		return err
	}
	s.handler = s.basePipeline(http.HandlerFunc(s.dispatch))
	return nil
}

func (s *Server) bindVerifier(ep *endpoint) error {
	if ep.policy != contract.PolicyRequireAuth && ep.policy != contract.PolicyRequirePerm {
		return nil
	}
	if ep.authScheme != "" {
		v, ok := s.namedAuth[ep.authScheme]
		if !ok {
			return fmt.Errorf("httpx: %s %s unknown auth scheme %q", ep.method, ep.pattern, ep.authScheme)
		}
		ep.verifier = v
		return nil
	}
	if s.namedAuth != nil {
		return fmt.Errorf("httpx: %s %s requires UseAuthScheme", ep.method, ep.pattern)
	}
	if s.verifier == nil {
		return fmt.Errorf("httpx: %s %s requires auth verifier", ep.method, ep.pattern)
	}
	ep.verifier = s.verifier
	return nil
}

func (s *Server) dispatch(w http.ResponseWriter, r *http.Request) {
	if _, pat := s.mux.Handler(r); pat != "" {
		s.mux.ServeHTTP(w, r)
		return
	}
	var allowed []string
	for m := range s.methods {
		r2 := *r
		r2.Method = m
		if _, pat := s.mux.Handler(&r2); pat != "" {
			allowed = append(allowed, m)
			if m == http.MethodGet {
				allowed = append(allowed, http.MethodHead)
			}
		}
	}
	if len(allowed) > 0 {
		slices.Sort(allowed)
		allowed = slices.Compact(allowed)
		w.Header().Set("Allow", strings.Join(allowed, ", "))
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		s.writeError(w, r, contract.NewError(contract.KindInvalidArgument, "METHOD_NOT_ALLOWED", "method not allowed"), http.StatusMethodNotAllowed)
		return
	}
	s.writeError(w, r, contract.NewError(contract.KindNotFound, "NOT_FOUND", "route not found"), http.StatusNotFound)
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := s.Build(); err != nil {
		s.writeError(w, r, contract.NewError(contract.KindInternal, "SERVICE_MISCONFIGURED", "service misconfigured"), http.StatusInternalServerError)
		return
	}
	s.handler.ServeHTTP(w, r)
}

func (s *Server) handleErr(w http.ResponseWriter, r *http.Request, err error) {
	var se *statusError
	ce, status := (*contract.Error)(nil), 0
	if errors.As(err, &se) {
		ce, status = se.ce, se.status
	} else {
		ce, status = contract.ResolveError(err, s.errorMapper)
	}
	if status >= 500 || status == 499 || ce.LogLevel() >= slog.LevelWarn {
		attrs := []slog.Attr{
			slog.String("request_id", RequestIDFromContext(r.Context())),
			slog.String("trace_id", TraceIDFromContext(r.Context())),
			slog.String("method", r.Method), slog.String("path", r.URL.Path),
			slog.Int("status", status), slog.String("code", ce.Code()),
		}
		if status >= 500 || status == 499 {
			attrs = append(attrs, slog.String("cause_chain", causeChain(err)))
		}
		s.logger.LogAttrs(r.Context(), ce.LogLevel(), "request error", attrs...)
	}
	s.writeError(w, r, ce, status)
}

func (s *Server) writeError(w http.ResponseWriter, r *http.Request, ce *contract.Error, status int) {
	if err := s.errCodec.EncodeError(w, r, ce, status, RequestIDFromContext(r.Context()), TraceIDFromContext(r.Context())); err != nil {
		s.logger.ErrorContext(r.Context(), "encode error failed", "err", err)
	}
}

func (s *Server) Name() string             { return s.name }
func (s *Server) Role() host.TransportRole { return host.RoleEntry }
func (s *Server) Bind(_ context.Context) (host.EndpointAddr, error) {
	if err := s.Build(); err != nil {
		return host.EndpointAddr{}, err
	}
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		return host.EndpointAddr{}, err
	}
	s.mu.Lock()
	s.ln = ln
	s.srv = &http.Server{Handler: s.handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: s.timeout + 5*time.Second, IdleTimeout: 60 * time.Second}
	s.mu.Unlock()
	return host.EndpointAddr{Protocol: "http", Addr: ln.Addr().String()}, nil
}

func (s *Server) Serve(_ context.Context) error {
	s.mu.Lock()
	ln, srv := s.ln, s.srv
	s.mu.Unlock()
	if ln == nil || srv == nil {
		return errors.New("httpx: Serve called before Bind")
	}
	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *Server) Drain(ctx context.Context) error {
	s.mu.Lock()
	srv := s.srv
	s.mu.Unlock()
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}
