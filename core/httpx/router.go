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

// Server implements host.Transport (RoleEntry) and http.Handler over Go 1.22+ ServeMux.
type Server struct {
	name           string
	addr           string
	logger         *slog.Logger
	maxBodyBytes   int64
	timeout        time.Duration
	readHeaderTime time.Duration
	readTimeout    time.Duration
	writeTimeout   time.Duration
	idleTimeout    time.Duration
	docsEnabled    bool
	docsHandler    http.Handler

	respCodec      spi.ResponseCodec
	errCodec       spi.ErrorCodec
	errorMapper    contract.ErrorMapper
	traceExtractor spi.TraceExtractor

	verifier    contract.AuthVerifier
	namedAuth   map[string]contract.AuthVerifier
	preAuthMws  []Middleware
	postAuthMws []Middleware

	endpoints []*endpoint
	buildErrs []error
	methods   map[string]struct{}

	mux     *http.ServeMux
	handler http.Handler
	once    sync.Once
	buildEr error

	mu  sync.Mutex
	ln  net.Listener
	srv *http.Server
}

// Option configures a Server at construction time.
type Option func(*Server) error

func WithName(name string) Option {
	return func(s *Server) error {
		if name == "" {
			return errors.New("httpx: WithName requires non-empty name")
		}
		s.name = name
		return nil
	}
}

func WithAddr(addr string) Option {
	return func(s *Server) error {
		if addr == "" {
			return errors.New("httpx: WithAddr requires non-empty addr")
		}
		s.addr = addr
		return nil
	}
}

func WithLogger(l *slog.Logger) Option {
	return func(s *Server) error {
		if l == nil {
			return errors.New("httpx: WithLogger requires non-nil logger")
		}
		s.logger = l
		return nil
	}
}

func WithMaxBodyBytes(n int64) Option {
	return func(s *Server) error {
		if n <= 0 {
			return errors.New("httpx: WithMaxBodyBytes must be positive")
		}
		s.maxBodyBytes = n
		return nil
	}
}

func WithTimeout(d time.Duration) Option {
	return func(s *Server) error {
		if d < time.Millisecond {
			return errors.New("httpx: WithTimeout must be >= 1ms")
		}
		s.timeout = d
		return nil
	}
}

func WithAuthVerifier(v contract.AuthVerifier) Option {
	return func(s *Server) error {
		if contract.IsNil(v) {
			return errors.New("httpx: WithAuthVerifier requires non-nil verifier")
		}
		if s.namedAuth != nil {
			return errors.New("httpx: WithAuthVerifier conflicts with WithAuthScheme")
		}
		s.verifier = v
		return nil
	}
}

func WithAuthScheme(scheme contract.AuthScheme, v contract.AuthVerifier) Option {
	return func(s *Server) error {
		if s.verifier != nil {
			return errors.New("httpx: WithAuthScheme conflicts with WithAuthVerifier")
		}
		if s.namedAuth == nil {
			s.namedAuth = make(map[string]contract.AuthVerifier)
		}
		return contract.RegisterAuthScheme(s.namedAuth, scheme, v)
	}
}

func WithResponseCodec(c spi.ResponseCodec) Option {
	return func(s *Server) error {
		if contract.IsNil(c) {
			return errors.New("httpx: WithResponseCodec requires non-nil codec")
		}
		s.respCodec = c
		return nil
	}
}

func WithErrorCodec(c spi.ErrorCodec) Option {
	return func(s *Server) error {
		if contract.IsNil(c) {
			return errors.New("httpx: WithErrorCodec requires non-nil codec")
		}
		s.errCodec = c
		return nil
	}
}

func WithErrorMapper(m contract.ErrorMapper) Option {
	return func(s *Server) error {
		s.errorMapper = m
		return nil
	}
}

func WithTraceExtractor(fn spi.TraceExtractor) Option {
	return func(s *Server) error {
		s.traceExtractor = fn
		return nil
	}
}

func WithMiddleware(mws ...Middleware) Option {
	return func(s *Server) error {
		for _, mw := range mws {
			if mw == nil {
				return errors.New("httpx: WithMiddleware received nil middleware")
			}
			s.preAuthMws = append(s.preAuthMws, mw)
		}
		return nil
	}
}

func WithPostAuthMiddleware(mws ...Middleware) Option {
	return func(s *Server) error {
		for _, mw := range mws {
			if mw == nil {
				return errors.New("httpx: WithPostAuthMiddleware received nil middleware")
			}
			s.postAuthMws = append(s.postAuthMws, mw)
		}
		return nil
	}
}

func WithDocsEnabled(enabled bool) Option {
	return func(s *Server) error { s.docsEnabled = enabled; return nil }
}

func WithDocsHandler(h http.Handler) Option {
	return func(s *Server) error {
		if contract.IsNil(h) {
			return errors.New("httpx: WithDocsHandler requires non-nil handler")
		}
		s.docsHandler = h
		return nil
	}
}

// New constructs a Server with validated options (errors joined fail-fast).
func New(opts ...Option) (*Server, error) {
	s := &Server{
		name:           "http",
		addr:           ":8080",
		logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		maxBodyBytes:   defaultMaxBodyBytes,
		timeout:        defaultTimeout,
		readHeaderTime: 5 * time.Second,
		readTimeout:    15 * time.Second,
		writeTimeout:   30 * time.Second,
		idleTimeout:    60 * time.Second,
		respCodec:      jsonResponseCodec{},
		errCodec:       jsonErrorCodec{},
		methods:        make(map[string]struct{}),
		mux:            http.NewServeMux(),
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

// EndpointOption configures an individual endpoint.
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
		e.policy = contract.PolicyRequirePerm
		e.perm = perm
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

func Errors(specs ...contract.ErrorSpec) EndpointOption {
	return func(e *endpoint) error { e.errorSpecs = append(e.errorSpecs, specs...); return nil }
}

// Router is implemented by *Server and *Group for unified route registration.
type Router interface {
	server() *Server
	fullPattern(pattern string) string
	groupMws() []Middleware
	Raw(method, pattern string, h http.Handler, opts ...EndpointOption)
}

func (s *Server) server() *Server             { return s }
func (s *Server) fullPattern(p string) string { return p }
func (s *Server) groupMws() []Middleware      { return nil }

// Group prefixes routes and attaches group-scoped middleware before AuthGate.
type Group struct {
	srv    *Server
	prefix string
	mws    []Middleware
}

func (s *Server) Group(prefix string, mws ...Middleware) *Group {
	return &Group{srv: s, prefix: prefix, mws: slices.Clone(mws)}
}

func (g *Group) Group(prefix string, mws ...Middleware) *Group {
	return &Group{srv: g.srv, prefix: joinPath(g.prefix, prefix), mws: append(slices.Clone(g.mws), mws...)}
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
	method     string
	pattern    string
	policy     contract.AuthPolicy
	perm       string
	authScheme string
	verifier   contract.AuthVerifier
	status     int
	errorSpecs []contract.ErrorSpec
	groupMws   []Middleware
	handler    http.Handler
}

func (s *Server) applyEndpointOpts(ep *endpoint, opts []EndpointOption) {
	for _, opt := range opts {
		if opt == nil {
			s.buildErrs = append(s.buildErrs, fmt.Errorf("httpx: %s %s has nil endpoint option", ep.method, ep.pattern))
			continue
		}
		if err := opt(ep); err != nil {
			s.buildErrs = append(s.buildErrs, fmt.Errorf("httpx: %s %s: %w", ep.method, ep.pattern, err))
		}
	}
}

func validMethod(m string) bool {
	if m == "" {
		return false
	}
	for i := 0; i < len(m); i++ {
		if m[i] < 'A' || m[i] > 'Z' {
			return false
		}
	}
	return true
}

func registerTyped[Req, Resp any](r Router, method, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
	s := r.server()
	full := r.fullPattern(pattern)
	if fn == nil {
		s.buildErrs = append(s.buildErrs, fmt.Errorf("httpx: %s %s has nil handler", method, full))
		return
	}
	reqType, respType := reflect.TypeFor[Req](), reflect.TypeFor[Resp]()
	plan, err := compileBindPlan(reqType, respType, full)
	if err != nil {
		s.buildErrs = append(s.buildErrs, fmt.Errorf("httpx: %s %s: %w", method, full, err))
		return
	}
	ep := &endpoint{method: method, pattern: full, status: http.StatusOK, groupMws: slices.Clone(r.groupMws())}
	if plan.respEmpty {
		ep.status = http.StatusNoContent
	}
	s.applyEndpointOpts(ep, opts)
	ep.handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req Req
		if !plan.reqEmpty {
			if err := plan.bind(r, reflect.ValueOf(&req).Elem()); err != nil {
				s.handleErr(w, r, err)
				return
			}
		}
		resp, err := fn(r.Context(), req)
		if err != nil {
			s.handleErr(w, r, err)
			return
		}
		if err := s.respCodec.Encode(w, r, ep.status, resp); err != nil {
			s.logger.ErrorContext(r.Context(), "encode response failed", "err", err)
		}
	})
	s.endpoints = append(s.endpoints, ep)
}

func Get[Req, Resp any](r Router, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
	registerTyped(r, http.MethodGet, pattern, fn, opts...)
}
func Post[Req, Resp any](r Router, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
	registerTyped(r, http.MethodPost, pattern, fn, opts...)
}
func Put[Req, Resp any](r Router, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
	registerTyped(r, http.MethodPut, pattern, fn, opts...)
}
func Patch[Req, Resp any](r Router, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
	registerTyped(r, http.MethodPatch, pattern, fn, opts...)
}
func Delete[Req, Resp any](r Router, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
	registerTyped(r, http.MethodDelete, pattern, fn, opts...)
}

// Raw registers a low-level http.Handler inside the full middleware & auth pipeline.
func (s *Server) Raw(method, pattern string, h http.Handler, opts ...EndpointOption) {
	registerRaw(s, method, pattern, h, opts...)
}

func registerRaw(r Router, method, pattern string, h http.Handler, opts ...EndpointOption) {
	s := r.server()
	full := r.fullPattern(pattern)
	if !validMethod(method) {
		s.buildErrs = append(s.buildErrs, fmt.Errorf("httpx: invalid Raw method %q for %s", method, full))
		return
	}
	if contract.IsNil(h) {
		s.buildErrs = append(s.buildErrs, fmt.Errorf("httpx: %s %s has nil handler", method, full))
		return
	}
	ep := &endpoint{method: method, pattern: full, groupMws: slices.Clone(r.groupMws()), handler: h}
	s.applyEndpointOpts(ep, opts)
	s.endpoints = append(s.endpoints, ep)
}

// Build validates all endpoints, binds auth verifiers, and freezes the ServeMux.
func (s *Server) Build() error {
	s.once.Do(func() { s.buildEr = s.build() })
	return s.buildEr
}

func (s *Server) build() error {
	errs := slices.Clone(s.buildErrs)
	hasHealthz := false
	for _, ep := range s.endpoints {
		if ep.method == http.MethodGet && ep.pattern == "/healthz" {
			hasHealthz = true
		}
		if ep.policy == contract.PolicyUnset {
			errs = append(errs, fmt.Errorf("httpx: %s %s missing auth policy", ep.method, ep.pattern))
			continue
		}
		if ep.policy == contract.PolicyRequireAuth || ep.policy == contract.PolicyRequirePerm {
			if ep.authScheme != "" {
				v, ok := s.namedAuth[ep.authScheme]
				if !ok {
					errs = append(errs, fmt.Errorf("httpx: %s %s unknown auth scheme %q", ep.method, ep.pattern, ep.authScheme))
					continue
				}
				ep.verifier = v
			} else if s.namedAuth != nil {
				errs = append(errs, fmt.Errorf("httpx: %s %s requires UseAuthScheme", ep.method, ep.pattern))
				continue
			} else if s.verifier == nil {
				errs = append(errs, fmt.Errorf("httpx: %s %s requires auth verifier", ep.method, ep.pattern))
				continue
			} else {
				ep.verifier = s.verifier
			}
		}
		s.methods[ep.method] = struct{}{}
		h := chainMiddleware(ep.handler, s.postAuthMws)
		h = s.authGate(ep, h)
		h = chainMiddleware(h, ep.groupMws)
		s.mux.Handle(ep.method+" "+ep.pattern, h)
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	if !hasHealthz {
		s.methods[http.MethodGet] = struct{}{}
		s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		})
	}
	if s.docsEnabled && s.docsHandler != nil {
		s.mux.Handle("GET /docs", s.docsHandler)
	}
	s.handler = s.basePipeline(http.HandlerFunc(s.dispatch))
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
			if m == http.MethodGet && !slices.Contains(allowed, http.MethodHead) {
				allowed = append(allowed, http.MethodHead)
			}
		}
	}
	if len(allowed) > 0 {
		slices.Sort(allowed)
		allow := strings.Join(allowed, ", ")
		w.Header().Set("Allow", allow)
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
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.handler.ServeHTTP(w, r)
}

func (s *Server) handleErr(w http.ResponseWriter, r *http.Request, err error) {
	var se *statusError
	if errors.As(err, &se) {
		s.writeError(w, r, se.ce, se.status)
		return
	}
	ce, status := contract.ResolveError(err, s.errorMapper)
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
	s.srv = &http.Server{
		Handler:           s.handler,
		ReadHeaderTimeout: s.readHeaderTime,
		ReadTimeout:       s.readTimeout,
		WriteTimeout:      s.writeTimeout,
		IdleTimeout:       s.idleTimeout,
	}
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
