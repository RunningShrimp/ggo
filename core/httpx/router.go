package httpx

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"path"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
)

const (
	defaultMaxBodyBytes int64 = 1 << 20
	defaultTimeout            = 30 * time.Second
)

type rawWriterKey struct{}

// EndpointMeta exposes read-only compiled endpoint metadata for OpenAPI/tooling.
type EndpointMeta struct {
	Method        string
	Pattern       string
	Policy        contract.AuthPolicy
	Perm          string
	AuthScheme    string
	SuccessStatus int
	ReqType       reflect.Type
	RespType      reflect.Type
	ErrorSpecs    []contract.ErrorSpec
	Fields        []FieldMeta
	Tags          []string
	Summary       string
	MaxBodyBytes  int64
	Meta          map[string]any
}

// Server implements host.Transport (RoleEntry) and http.Handler over Go 1.22+ ServeMux.
type Server struct {
	name, addr              string
	logger                  *slog.Logger
	maxBodyBytes            int64
	timeout                 time.Duration
	docsEnabled             bool
	docsHandler             http.Handler
	respCodec               ResponseCodec
	errCodec                ErrorCodec
	errorMapper             contract.ErrorMapper
	traceExtractor          spi.TraceExtractor
	verifier                contract.AuthVerifier
	namedAuth               map[string]contract.AuthVerifier
	authSchemes             []contract.AuthScheme
	preAuthMws, postAuthMws []Middleware
	invokers                []spi.Middleware
	endpoints               []*endpoint
	buildErrs               []error
	postBuildErr            atomic.Bool
	methods                 map[string]struct{}
	mux                     *http.ServeMux
	handler                 http.Handler
	once                    sync.Once
	buildErr                error
	mu                      sync.Mutex
	ln, listener            net.Listener
	served, built           bool
	baseCtx                 context.Context
	cancelBase              context.CancelFunc
	limits                  map[string]int64
	srv                     *http.Server
}

// Option configures a Server.
type Option func(*Server) error

func withNonEmpty(label, v string, set func(*Server)) Option {
	return contract.CheckedOption(v != "", "httpx: "+label+" requires non-empty value", set)
}

func withNonNil(label string, v any, set func(*Server)) Option {
	return contract.CheckedOption(!contract.IsNil(v), "httpx: "+label+" requires non-nil value", set)
}

// WithName sets the Server transport name.
func WithName(v string) Option { return withNonEmpty("WithName", v, func(s *Server) { s.name = v }) }

// WithAddr sets the TCP listen address used when no custom listener is provided.
func WithAddr(v string) Option { return withNonEmpty("WithAddr", v, func(s *Server) { s.addr = v }) }

// WithLogger sets the logger used for access logs, errors, and recovered panics.
func WithLogger(l *slog.Logger) Option {
	return withNonNil("WithLogger", l, func(s *Server) { s.logger = l })
}

// WithResponseCodec overrides the default JSON response encoder.
func WithResponseCodec(c ResponseCodec) Option {
	return withNonNil("WithResponseCodec", c, func(s *Server) { s.respCodec = c })
}

// WithErrorCodec overrides the default JSON error encoder.
func WithErrorCodec(c ErrorCodec) Option {
	return withNonNil("WithErrorCodec", c, func(s *Server) { s.errCodec = c })
}

// WithDocsHandler sets the handler mounted at /docs and /docs/ when enabled.
func WithDocsHandler(h http.Handler) Option {
	return withNonNil("WithDocsHandler", h, func(s *Server) { s.docsHandler = h })
}

// WithMaxBodyBytes sets the default maximum request body size in bytes.
func WithMaxBodyBytes(n int64) Option {
	return contract.CheckedOption(n > 0, "httpx: WithMaxBodyBytes must be positive", func(s *Server) { s.maxBodyBytes = n })
}

// WithTimeout sets the default per-request timeout for typed endpoints.
func WithTimeout(d time.Duration) Option {
	return contract.CheckedOption(d >= time.Millisecond, "httpx: WithTimeout must be >= 1ms", func(s *Server) { s.timeout = d })
}

// WithAuthVerifier sets the default AuthVerifier for protected routes.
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

// WithAuthScheme registers a named AuthScheme and its verifier.
func WithAuthScheme(scheme contract.AuthScheme, v contract.AuthVerifier) Option {
	return func(s *Server) error {
		if s.verifier != nil {
			return errors.New("httpx: WithAuthScheme conflicts with WithAuthVerifier")
		}
		if s.namedAuth == nil {
			s.namedAuth = map[string]contract.AuthVerifier{}
		}
		if err := contract.RegisterAuthScheme(s.namedAuth, scheme, v); err != nil {
			return err
		}
		s.authSchemes = append(s.authSchemes, scheme)
		return nil
	}
}

// WithErrorMapper sets a custom error mapper consulted by contract.ResolveError.
func WithErrorMapper(m contract.ErrorMapper) Option {
	return func(s *Server) error { s.errorMapper = m; return nil }
}

// WithTraceExtractor configures trace ID extraction from request context.
func WithTraceExtractor(fn spi.TraceExtractor) Option {
	return func(s *Server) error { s.traceExtractor = fn; return nil }
}

// WithDocsEnabled toggles mounting of /docs and /docs/ when a docs handler is set.
func WithDocsEnabled(v bool) Option {
	return func(s *Server) error { s.docsEnabled = v; return nil }
}

// WithMiddleware appends pre-authentication HTTP middleware.
func WithMiddleware(mws ...Middleware) Option {
	return func(s *Server) error { return appendMws(&s.preAuthMws, mws, "WithMiddleware") }
}

// WithPostAuthMiddleware appends post-authentication HTTP middleware.
func WithPostAuthMiddleware(mws ...Middleware) Option {
	return func(s *Server) error { return appendMws(&s.postAuthMws, mws, "WithPostAuthMiddleware") }
}

// WithInvokerMiddleware appends transport-agnostic spi.Middleware wrapping endpoints.
func WithInvokerMiddleware(mws ...spi.Middleware) Option {
	return func(s *Server) error { return appendMws(&s.invokers, mws, "WithInvokerMiddleware") }
}

func appendMws[M any](dst *[]M, mws []M, label string) error {
	for _, mw := range mws {
		if contract.IsNil(mw) {
			return fmt.Errorf("httpx: %s received nil middleware", label)
		}
		*dst = append(*dst, mw)
	}
	return nil
}

// New constructs a Server with validated options.
func New(opts ...Option) (*Server, error) {
	s := &Server{
		name: "http", addr: ":8080", logger: slog.New(slog.DiscardHandler),
		maxBodyBytes: defaultMaxBodyBytes, timeout: defaultTimeout,
		respCodec: jsonResponseCodec{}, errCodec: NewJSONErrorCodec(),
		methods: map[string]struct{}{}, mux: http.NewServeMux(),
		srv: &http.Server{ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, WriteTimeout: -1, IdleTimeout: 60 * time.Second},
	}
	var errs []error
	for i, opt := range opts {
		if opt == nil {
			errs = append(errs, fmt.Errorf("httpx: option[%d] is nil", i))
		} else if err := opt(s); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	return s, nil
}

// EndpointOption configures a single registered endpoint.
type EndpointOption func(*endpoint) error

func epNonEmpty(label, v string, set func(*endpoint)) EndpointOption {
	return contract.CheckedOption(strings.TrimSpace(v) != "", "httpx: "+label+" requires non-empty value", set)
}

// WithTags attaches OpenAPI tags to an endpoint.
func WithTags(tags ...string) EndpointOption {
	return func(e *endpoint) error { e.Tags = append(e.Tags, tags...); return nil }
}

// WithSummary sets the endpoint summary string.
func WithSummary(summary string) EndpointOption {
	return epNonEmpty("WithSummary", summary, func(e *endpoint) { e.Summary = summary })
}

// WithEndpointMeta stores a key-value entry in endpoint metadata.
func WithEndpointMeta(key string, val any) EndpointOption {
	return epNonEmpty("WithEndpointMeta", key, func(e *endpoint) {
		if e.Meta == nil {
			e.Meta = make(map[string]any)
		}
		e.Meta[key] = val
	})
}

// MaxBodyBytes overrides the server body size limit for an endpoint.
// Passing 0 disables httpx-level MaxBytesReader wrapping for streaming routes
// that enforce their own per-frame size limits.
func MaxBodyBytes(n int64) EndpointOption {
	return contract.CheckedOption(n >= 0, "httpx: MaxBodyBytes must not be negative", func(e *endpoint) {
		e.MaxBodyBytes, e.hasMaxBody = n, true
	})
}

// WithoutServerMiddleware skips server-level post-auth and invoker middleware
// on this endpoint (useful for mounted sub-transports with their own pipeline).
func WithoutServerMiddleware() EndpointOption {
	return func(e *endpoint) error { e.skipServerMw = true; return nil }
}

// Public declares an endpoint accessible without authentication.
func Public() EndpointOption {
	return func(e *endpoint) error { e.Policy = contract.PolicyPublic; return nil }
}

// RequireAuth declares an endpoint requiring an authenticated principal.
func RequireAuth() EndpointOption {
	return func(e *endpoint) error { e.Policy = contract.PolicyRequireAuth; return nil }
}

// RequirePerm declares an endpoint requiring authentication and the given permission.
func RequirePerm(p string) EndpointOption {
	return epNonEmpty("RequirePerm", p, func(e *endpoint) { e.Policy, e.Perm = contract.PolicyRequirePerm, p })
}

// UseAuthScheme selects a named AuthScheme registered via WithAuthScheme.
func UseAuthScheme(n string) EndpointOption {
	return epNonEmpty("UseAuthScheme", n, func(e *endpoint) { e.AuthScheme = n })
}

// SuccessStatus overrides the HTTP 2xx status code written on success.
func SuccessStatus(code int) EndpointOption {
	return contract.CheckedOption(code >= 200 && code < 300, fmt.Sprintf("httpx: invalid success status %d", code), func(e *endpoint) { e.SuccessStatus = code })
}

// Timeout overrides the per-request context timeout for an endpoint.
func Timeout(d time.Duration) EndpointOption {
	return contract.CheckedOption(d >= time.Millisecond, "httpx: Timeout must be >= 1ms", func(e *endpoint) { e.timeout = d })
}

// Errors declares documented ErrorSpec responses for OpenAPI/tooling.
func Errors(specs ...contract.ErrorSpec) EndpointOption {
	return func(e *endpoint) error { e.ErrorSpecs = append(e.ErrorSpecs, specs...); return nil }
}

// Router is implemented by *Server and *Group for route registration.
type Router interface {
	server() *Server
	fullPattern(string) string
	groupMws() []Middleware
	Raw(string, string, http.Handler, ...EndpointOption)
}

func (s *Server) server() *Server             { return s }
func (s *Server) fullPattern(p string) string { return p }
func (s *Server) groupMws() []Middleware      { return nil }

// Group scopes routes under a shared path prefix and middleware chain.
type Group struct {
	srv       *Server
	prefix    string
	mws, post []Middleware
}

// Group creates a route group under prefix with optional pre-auth middleware.
func (s *Server) Group(prefix string, mws ...Middleware) *Group {
	return newGroup(s, prefix, nil, mws)
}

// Group creates a nested child group inheriting parent middleware.
func (g *Group) Group(prefix string, mws ...Middleware) *Group {
	child := newGroup(g.srv, joinPath(g.prefix, prefix), g.mws, mws)
	child.post = slices.Clone(g.post)
	return child
}

func newGroup(s *Server, prefix string, base, extra []Middleware) *Group {
	s.mu.Lock()
	built := s.built
	s.mu.Unlock()
	if built {
		s.addBuildErr(fmt.Errorf("httpx: Group %q registered after Build", prefix))
	}
	clean := slices.Clone(base)
	if err := appendMws(&clean, extra, "Group"); err != nil {
		s.addBuildErr(err)
	}
	return &Group{srv: s, prefix: prefix, mws: clean}
}

func (g *Group) server() *Server             { return g.srv }
func (g *Group) fullPattern(p string) string { return joinPath(g.prefix, p) }
func (g *Group) groupMws() []Middleware      { return g.mws }

// UsePostAuth appends middleware executed after authentication for routes in g.
func (g *Group) UsePostAuth(mws ...Middleware) {
	g.srv.mu.Lock()
	built := g.srv.built
	g.srv.mu.Unlock()
	if built {
		g.srv.addBuildErr(fmt.Errorf("httpx: UsePostAuth on %q called after Build", g.prefix))
		return
	}
	if err := appendMws(&g.post, mws, "UsePostAuth"); err != nil {
		g.srv.addBuildErr(err)
	}
}

// Mount registers h for all HTTP methods under the joined prefix.
func (g *Group) Mount(prefix string, h http.Handler, opts ...EndpointOption) {
	registerRaw(g, "*", prefix, h, true, opts...)
}

// Mount registers h for all HTTP methods under prefix.
func (s *Server) Mount(prefix string, h http.Handler, opts ...EndpointOption) {
	registerRaw(s, "*", prefix, h, true, opts...)
}

// Raw registers an http.Handler for method and pattern under g.
func (g *Group) Raw(m, p string, h http.Handler, opts ...EndpointOption) {
	registerRaw(g, m, p, h, false, opts...)
}

func joinPath(prefix, p string) string {
	if prefix == "" {
		return p
	}
	if p == "" {
		return prefix
	}
	if prefix == "/" {
		if strings.HasPrefix(p, "/") {
			return p
		}
		return "/" + p
	}
	if p == "/" {
		return strings.TrimRight(prefix, "/") + "/"
	}
	return strings.TrimRight(prefix, "/") + "/" + strings.TrimLeft(p, "/")
}

type endpoint struct {
	EndpointMeta
	verifier       contract.AuthVerifier
	raw            bool
	hasMaxBody     bool
	skipServerMw   bool
	timeout        time.Duration
	groupMws, post []Middleware
	handler        http.Handler
}

func (s *Server) addBuildErr(err error) {
	s.mu.Lock()
	s.buildErrs = append(s.buildErrs, err)
	if s.built {
		s.postBuildErr.Store(true)
	}
	s.mu.Unlock()
}

func (s *Server) newEndpoint(r Router, method, pattern string, fields []FieldMeta, status int, opts []EndpointOption) *endpoint {
	ep := &endpoint{
		EndpointMeta: EndpointMeta{Method: method, Pattern: r.fullPattern(pattern), SuccessStatus: status, Fields: fields},
		groupMws:     slices.Clone(r.groupMws()),
	}
	if g, ok := r.(*Group); ok {
		ep.post = slices.Clone(g.post)
	}
	for _, opt := range opts {
		if opt == nil {
			s.addBuildErr(fmt.Errorf("httpx: %s %s has nil endpoint option", ep.Method, ep.Pattern))
		} else if err := opt(ep); err != nil {
			s.addBuildErr(fmt.Errorf("httpx: %s %s: %w", ep.Method, ep.Pattern, err))
		}
	}
	return ep
}

func validMethod(m string) bool {
	return m != "" && strings.IndexFunc(m, func(r rune) bool { return r < 'A' || r > 'Z' }) == -1
}

func isSensitiveHeader(k string) bool {
	return k == "authorization" || k == "cookie" || k == "proxy-authorization" || k == "x-api-key"
}

func (ep *endpoint) callMeta(r *http.Request) *spi.CallMeta {
	m := &spi.CallMeta{
		Transport: "http", Operation: ep.Pattern, Metadata: make(map[string]string, len(r.Header)+2),
		IdempotencyKey: r.Header.Get("Idempotency-Key"), TraceParent: r.Header.Get("Traceparent"),
	}
	m.Principal, m.HasPrincipal = contract.PrincipalFromContext(r.Context())
	for k, vs := range r.Header {
		if len(vs) > 0 {
			if lk := strings.ToLower(k); !isSensitiveHeader(lk) {
				m.Metadata[lk] = vs[0]
			}
		}
	}
	m.Metadata[":method"], m.Metadata[":path"] = r.Method, r.URL.RequestURI()
	return m
}

func registerTyped[Req, Resp any](r Router, method, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
	s, full := r.server(), r.fullPattern(pattern)
	if fn == nil {
		s.addBuildErr(fmt.Errorf("httpx: %s %s has nil handler", method, full))
		return
	}
	plan, err := compileBindPlan(reflect.TypeFor[Req](), reflect.TypeFor[Resp](), full)
	if err != nil {
		s.addBuildErr(fmt.Errorf("httpx: %s %s: %w", method, full, err))
		return
	}
	status := http.StatusOK
	if plan.respEmpty {
		status = http.StatusNoContent
	}
	ep := s.newEndpoint(r, method, pattern, plan.fields, status, opts)
	ep.ReqType, ep.RespType = reflect.TypeFor[Req](), reflect.TypeFor[Resp]()
	var invoke spi.Invoker
	if !ep.skipServerMw && len(s.invokers) > 0 {
		base := func(ctx context.Context, _ *spi.CallMeta, v any) (any, error) { return fn(ctx, v.(Req)) }
		invoke = spi.Chain(base, s.invokers...)
	}
	type reqBox[T any] struct {
		val T
		rv  reflect.Value
	}
	var reqPool *sync.Pool
	if !plan.reqEmpty && !plan.hasCustomVal && !plan.hasCustomValCtx && !plan.hasNestedCustom {
		reqPool = &sync.Pool{New: func() any {
			b := new(reqBox[Req])
			b.rv = reflect.ValueOf(&b.val).Elem()
			return b
		}}
	}
	_, isDefaultCodec := s.respCodec.(jsonResponseCodec)
	var zero Req
	ep.handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		d := s.timeout
		if ep.timeout > 0 {
			d = ep.timeout
		}
		ctx, cancel := context.WithTimeout(req.Context(), d)
		defer cancel()
		if !isDefaultCodec || invoke != nil {
			req = req.WithContext(ctx)
		}
		var in Req
		if !plan.reqEmpty {
			var err error
			if reqPool != nil {
				box := reqPool.Get().(*reqBox[Req])
				err = plan.bind(ctx, req, box.rv)
				in = box.val
				box.val = zero
				reqPool.Put(box)
			} else {
				var customIn Req
				err = plan.bind(ctx, req, reflect.ValueOf(&customIn).Elem())
				in = customIn
			}
			if err != nil {
				if isDefaultCodec && invoke == nil {
					req = req.WithContext(ctx)
				}
				s.handleErr(w, req, err)
				return
			}
		}
		var resp any
		var err error
		if invoke == nil {
			resp, err = fn(ctx, in)
		} else {
			resp, err = invoke(ctx, ep.callMeta(req), in)
		}
		if err != nil {
			if isDefaultCodec && invoke == nil {
				req = req.WithContext(ctx)
			}
			s.handleErr(w, req, err)
			return
		}
		if err := s.respCodec.Encode(w, req, ep.SuccessStatus, resp); err != nil {
			s.logger.ErrorContext(ctx, "encode response failed", "request_id", RequestIDFromContext(ctx), "err", err)
			if !isCommitted(w) {
				if isDefaultCodec && invoke == nil {
					req = req.WithContext(ctx)
				}
				s.writeError(w, req, contract.NewError(contract.KindInternal, "", "internal server error"), http.StatusInternalServerError)
			}
		}
	})
	s.appendEndpoint(ep)
}

func (s *Server) appendEndpoint(ep *endpoint) {
	s.mu.Lock()
	if s.built {
		s.buildErrs = append(s.buildErrs, fmt.Errorf("httpx: %s %s registered after Build", ep.Method, ep.Pattern))
		s.postBuildErr.Store(true)
		s.mu.Unlock()
		return
	}
	s.endpoints = append(s.endpoints, ep)
	s.mu.Unlock()
}

// Get registers a typed GET endpoint.
func Get[Req, Resp any](r Router, p string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
	registerTyped(r, http.MethodGet, p, fn, opts...)
}

// Post registers a typed POST endpoint.
func Post[Req, Resp any](r Router, p string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
	registerTyped(r, http.MethodPost, p, fn, opts...)
}

// Put registers a typed PUT endpoint.
func Put[Req, Resp any](r Router, p string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
	registerTyped(r, http.MethodPut, p, fn, opts...)
}

// Patch registers a typed PATCH endpoint.
func Patch[Req, Resp any](r Router, p string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
	registerTyped(r, http.MethodPatch, p, fn, opts...)
}

// Delete registers a typed DELETE endpoint.
func Delete[Req, Resp any](r Router, p string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption) {
	registerTyped(r, http.MethodDelete, p, fn, opts...)
}

// Raw registers an http.Handler for method and pattern.
func (s *Server) Raw(m, p string, h http.Handler, opts ...EndpointOption) {
	registerRaw(s, m, p, h, false, opts...)
}

func registerRaw(r Router, method, pattern string, h http.Handler, mount bool, opts ...EndpointOption) {
	s, full := r.server(), r.fullPattern(pattern)
	badMount := mount && (!strings.HasPrefix(full, "/") || strings.ContainsAny(full, " \t"))
	if (!mount && !validMethod(method)) || badMount || contract.IsNil(h) {
		s.addBuildErr(fmt.Errorf("httpx: invalid Raw route %q %s", method, full))
		return
	}
	ep := s.newEndpoint(r, method, pattern, nil, 0, opts)
	ep.raw = true
	ep.handler = h
	if !ep.skipServerMw && len(s.invokers) > 0 {
		call := spi.Chain(func(ctx context.Context, _ *spi.CallMeta, in any) (any, error) {
			w, _ := ctx.Value(rawWriterKey{}).(http.ResponseWriter)
			h.ServeHTTP(w, in.(*http.Request).WithContext(ctx))
			return nil, nil
		}, s.invokers...)
		ep.handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := context.WithValue(req.Context(), rawWriterKey{}, w)
			if _, err := call(ctx, ep.callMeta(req), req); err != nil && !isCommitted(w) {
				s.handleErr(w, req, err)
			}
		})
	}
	s.appendEndpoint(ep)
}

// AuthSchemes returns a cloned list of registered authentication schemes.
func (s *Server) AuthSchemes() []contract.AuthScheme { return slices.Clone(s.authSchemes) }

// Endpoints returns cloned read-only metadata for all registered endpoints.
func (s *Server) Endpoints() []EndpointMeta {
	s.mu.Lock()
	eps := slices.Clone(s.endpoints)
	s.mu.Unlock()
	out := make([]EndpointMeta, len(eps))
	for i, ep := range eps {
		out[i] = ep.EndpointMeta
		out[i].ErrorSpecs = slices.Clone(ep.ErrorSpecs)
		out[i].Fields = slices.Clone(ep.Fields)
		out[i].Tags = slices.Clone(ep.Tags)
		out[i].Meta = maps.Clone(ep.Meta)
	}
	return out
}

// Build freezes route registration, validates policies/schemes, and compiles the handler chain.
func (s *Server) Build() error {
	s.once.Do(func() { s.buildErr = s.build() })
	if s.postBuildErr.Load() {
		s.mu.Lock()
		extra := slices.Clone(s.buildErrs)
		s.mu.Unlock()
		return errors.Join(append([]error{s.buildErr}, extra...)...)
	}
	return s.buildErr
}

func safeHandle(mux *http.ServeMux, errs *[]error, pat string, h http.Handler) {
	defer func() {
		if rec := recover(); rec != nil {
			*errs = append(*errs, fmt.Errorf("httpx: invalid route %q: %v", pat, rec))
		}
	}()
	mux.Handle(pat, h)
}

func wrapBuiltin(pat string, h http.Handler, clearAuth bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if st := reqStateFromContext(r.Context()); st != nil {
			st.mu.Lock()
			st.routePattern = pat
			st.mu.Unlock()
		}
		if clearAuth {
			_, present := contract.PrincipalFromContext(r.Context())
			if present || contract.TenantFromContext(r.Context()) != "" {
				r = r.WithContext(contract.ClearPrincipal(r.Context()))
			}
		}
		h.ServeHTTP(w, r)
	})
}

func (s *Server) build() error {
	s.mu.Lock()
	s.built = true
	eps := slices.Clone(s.endpoints)
	errs := slices.Clone(s.buildErrs)
	s.buildErrs = nil
	s.mu.Unlock()
	var hasHealthz, hasDocs, hasDocsTree bool
	for _, ep := range eps {
		coversGet := ep.Method == http.MethodGet || ep.Method == "*"
		hasHealthz = hasHealthz || (coversGet && ep.Pattern == "/healthz")
		hasDocs = hasDocs || (coversGet && ep.Pattern == "/docs")
		hasDocsTree = hasDocsTree || (coversGet && ep.Pattern == "/docs/")
		if ep.Policy == contract.PolicyUnset {
			errs = append(errs, fmt.Errorf("httpx: %s %s missing auth policy", ep.Method, ep.Pattern))
			continue
		}
		if err := s.bindVerifier(ep); err != nil {
			errs = append(errs, err)
			continue
		}
		pattern := ep.Pattern
		if ep.Method != "*" {
			s.methods[ep.Method] = struct{}{}
			pattern = ep.Method + " " + pattern
		}
		if ep.hasMaxBody {
			if s.limits == nil {
				s.limits = make(map[string]int64)
			}
			if ep.MaxBodyBytes == 0 {
				s.limits[pattern] = -1
			} else {
				s.limits[pattern] = ep.MaxBodyBytes
			}
		}
		epH := ep.handler
		if ep.timeout > 0 && ep.raw {
			d, inner := ep.timeout, epH
			epH = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				ctx, cancel := context.WithTimeout(req.Context(), d)
				defer cancel()
				inner.ServeHTTP(w, req.WithContext(ctx))
			})
		}
		post := chainMiddleware(epH, ep.post)
		if !ep.skipServerMw {
			post = chainMiddleware(post, s.postAuthMws)
		}
		h := chainMiddleware(s.authGate(ep, post), ep.groupMws)
		safeHandle(s.mux, &errs, pattern, h)
	}
	if !hasHealthz {
		s.methods[http.MethodGet] = struct{}{}
		healthz := wrapBuiltin("/healthz", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_, _ = io.WriteString(w, `{"status":"ok"}`)
		}), true)
		safeHandle(s.mux, &errs, "GET /healthz", healthz)
	}
	if s.docsEnabled && s.docsHandler != nil {
		if !hasDocs {
			safeHandle(s.mux, &errs, "GET /docs", wrapBuiltin("/docs", s.docsHandler, false))
		}
		if !hasDocsTree {
			safeHandle(s.mux, &errs, "GET /docs/", wrapBuiltin("/docs/", s.docsHandler, false))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	s.handler = s.basePipeline(http.HandlerFunc(s.dispatch))
	return nil
}

func (s *Server) bindVerifier(ep *endpoint) error {
	if ep.Policy != contract.PolicyRequireAuth && ep.Policy != contract.PolicyRequirePerm {
		return nil
	}
	if ep.AuthScheme != "" {
		if v, ok := s.namedAuth[ep.AuthScheme]; ok {
			ep.verifier = v
			return nil
		}
		return fmt.Errorf("httpx: %s %s unknown auth scheme %q", ep.Method, ep.Pattern, ep.AuthScheme)
	}
	if s.namedAuth != nil {
		return fmt.Errorf("httpx: %s %s requires UseAuthScheme", ep.Method, ep.Pattern)
	}
	if s.verifier == nil {
		return fmt.Errorf("httpx: %s %s requires auth verifier", ep.Method, ep.Pattern)
	}
	ep.verifier = s.verifier
	return nil
}

func cleanURLPath(p string) string {
	if p == "" {
		return "/"
	}
	if p[0] != '/' {
		p = "/" + p
	}
	np := path.Clean(p)
	if p[len(p)-1] == '/' && np != "/" {
		if len(p) == len(np)+1 && strings.HasPrefix(p, np) {
			np = p
		} else {
			np += "/"
		}
	}
	return np
}

func (s *Server) dispatch(w http.ResponseWriter, r *http.Request) {
	if r.RequestURI == "*" {
		s.mux.ServeHTTP(w, r)
		return
	}
	h, pat := s.mux.Handler(r)
	if pat != "" {
		// ServeMux.Handler does not populate r.PathValue wildcards; only re-run
		// ServeHTTP when the matched pattern contains wildcard segments.
		if strings.IndexByte(pat, '{') >= 0 {
			s.mux.ServeHTTP(w, r)
			return
		}
		r.Pattern = pat
		h.ServeHTTP(w, r)
		return
	}
	if r.Method != http.MethodConnect {
		if ep := r.URL.EscapedPath(); cleanURLPath(ep) != ep {
			h.ServeHTTP(w, r)
			return
		}
	}
	var allowed []string
	for m := range s.methods {
		r2 := *r
		r2.Method = m
		if _, p := s.mux.Handler(&r2); p != "" {
			allowed = append(allowed, m)
			if m == http.MethodGet {
				allowed = append(allowed, http.MethodHead)
			}
		}
	}
	if len(allowed) > 0 {
		slices.Sort(allowed)
		w.Header().Set("Allow", strings.Join(slices.Compact(allowed), ", "))
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		s.writeError(w, r, contract.NewError(contract.KindInvalidArgument, "METHOD_NOT_ALLOWED", "method not allowed"), http.StatusMethodNotAllowed)
		return
	}
	s.writeError(w, r, contract.NewError(contract.KindNotFound, "NOT_FOUND", "route not found"), http.StatusNotFound)
}

// ServeHTTP builds the server on first call and dispatches r.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := s.Build(); err != nil {
		s.logger.ErrorContext(r.Context(), "httpx build failed", "err", err)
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
			slog.String("trace_id", s.resolveTraceID(r)),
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
	if err := s.errCodec.EncodeError(w, r, ce, status, RequestIDFromContext(r.Context()), s.resolveTraceID(r)); err != nil {
		s.logger.ErrorContext(r.Context(), "encode error failed", "err", err)
	}
}

// Name returns the Server transport name.
func (s *Server) Name() string { return s.name }

// Role returns host.RoleEntry.
func (s *Server) Role() host.TransportRole { return host.RoleEntry }

// Bind builds the server and opens its listener, returning the bound endpoint address.
func (s *Server) Bind(ctx context.Context) (host.EndpointAddr, error) {
	if ctx == nil {
		return host.EndpointAddr{}, errors.New("httpx: nil context")
	}
	if err := s.Build(); err != nil {
		return host.EndpointAddr{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ln != nil {
		return host.EndpointAddr{}, errors.New("httpx: Server already bound")
	}
	ln := s.listener
	if ln == nil {
		var err error
		if ln, err = net.Listen("tcp", s.addr); err != nil {
			return host.EndpointAddr{}, err
		}
	}
	baseCtx, cancelBase := context.WithCancel(context.WithoutCancel(ctx))
	s.baseCtx, s.cancelBase = baseCtx, cancelBase
	s.ln, s.served, s.srv.Handler = ln, false, s.handler
	s.srv.BaseContext = func(net.Listener) context.Context { return baseCtx }
	if s.srv.WriteTimeout < 0 {
		s.srv.WriteTimeout = s.timeout + 5*time.Second
	}
	protocol := "http"
	if s.srv.TLSConfig != nil {
		protocol = "https"
	}
	return host.EndpointAddr{Protocol: protocol, Addr: ln.Addr().String()}, nil
}

// Serve accepts incoming connections until Drain closes the listener or ctx is canceled.
func (s *Server) Serve(ctx context.Context) error {
	if ctx == nil {
		return errors.New("httpx: nil context")
	}
	s.mu.Lock()
	ln, srv, cancelBase := s.ln, s.srv, s.cancelBase
	if ln == nil || srv == nil {
		s.mu.Unlock()
		return errors.New("httpx: Serve called before Bind")
	}
	s.served = true
	s.mu.Unlock()
	if cancelBase != nil {
		stop := context.AfterFunc(ctx, cancelBase)
		defer stop()
	}
	var err error
	if srv.TLSConfig != nil {
		err = srv.ServeTLS(ln, "", "")
	} else {
		err = srv.Serve(ln)
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		if cancelBase != nil {
			cancelBase()
		}
		return err
	}
	return nil
}

// Drain gracefully shuts down the server within ctx and cancels baseCtx once finished.
func (s *Server) Drain(ctx context.Context) error {
	if ctx == nil {
		return errors.New("httpx: nil context")
	}
	s.mu.Lock()
	srv, ln, served, cancelBase := s.srv, s.ln, s.served, s.cancelBase
	if !served {
		s.ln = nil
	}
	s.mu.Unlock()
	if ln == nil {
		return nil
	}
	if cancelBase != nil {
		defer cancelBase()
	}
	if !served {
		if err := ln.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
			return err
		}
		return nil
	}
	err := srv.Shutdown(ctx)
	if err != nil {
		if cancelBase != nil {
			cancelBase()
		}
		_ = srv.Close()
	}
	return err
}
