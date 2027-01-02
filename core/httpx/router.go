package httpx

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
)

const (
	defaultMaxBodyBytes int64 = 1 << 20
	defaultTimeout            = 30 * time.Second
)

type rawWriterKey struct{}

// EndpointMeta exposes read-only compiled endpoint metadata for OpenAPI/tooling.
type EndpointMeta struct {
	Method, Pattern, Perm, AuthScheme, Summary string
	Policy                                     contract.AuthPolicy
	SuccessStatus                              int
	ReqType, RespType                          reflect.Type
	ErrorSpecs                                 []contract.ErrorSpec
	Fields                                     []FieldMeta
	Tags                                       []string
	MaxBodyBytes                               int64
	Meta                                       map[string]any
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
func WithSummary(s string) EndpointOption {
	return epNonEmpty("WithSummary", s, func(e *endpoint) { e.Summary = s })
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

func setPolicy(p contract.AuthPolicy) EndpointOption {
	return func(e *endpoint) error { e.Policy = p; return nil }
}

// Public declares an endpoint accessible without authentication.
func Public() EndpointOption { return setPolicy(contract.PolicyPublic) }

// RequireAuth declares an endpoint requiring an authenticated principal.
func RequireAuth() EndpointOption { return setPolicy(contract.PolicyRequireAuth) }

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
	set := func(e *endpoint) { e.SuccessStatus = code }
	return contract.CheckedOption(code >= 200 && code < 300, fmt.Sprintf("httpx: invalid success status %d", code), set)
}

// Timeout overrides the per-request context timeout for an endpoint.
func Timeout(d time.Duration) EndpointOption {
	set := func(e *endpoint) { e.timeout = d }
	return contract.CheckedOption(d >= time.Millisecond, "httpx: Timeout must be >= 1ms", set)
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
func (s *Server) Group(prefix string, mws ...Middleware) *Group { return newGroup(s, prefix, nil, mws) }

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
	switch {
	case prefix == "":
		return p
	case p == "":
		return prefix
	case prefix == "/" && strings.HasPrefix(p, "/"):
		return p
	case prefix == "/":
		return "/" + p
	case p == "/":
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
	if s.buildErrs = append(s.buildErrs, err); s.built {
		s.postBuildErr.Store(true)
	}
	s.mu.Unlock()
}

func (s *Server) newEndpoint(r Router, method, pattern string, status int, opts []EndpointOption) *endpoint {
	ep := &endpoint{EndpointMeta: EndpointMeta{Method: method, Pattern: r.fullPattern(pattern), SuccessStatus: status},
		groupMws: slices.Clone(r.groupMws())}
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

func (s *Server) isSensitive(k string) bool {
	_, ok := s.extraSensitive[k]
	return ok || isSensitiveHeader(k)
}

func (s *Server) callMeta(ep *endpoint, r *http.Request) *spi.CallMeta {
	m := &spi.CallMeta{
		Transport: "http", Operation: ep.Pattern, Metadata: make(map[string]string, len(r.Header)+2),
		IdempotencyKey: r.Header.Get("Idempotency-Key"), TraceParent: r.Header.Get("Traceparent"),
	}
	m.Principal, m.HasPrincipal = contract.PrincipalFromContext(r.Context())
	for k, vs := range r.Header {
		if lk := strings.ToLower(k); len(vs) > 0 && !s.isSensitive(lk) {
			m.Metadata[lk] = vs[0]
		}
	}
	m.Metadata[":method"], m.Metadata[":path"] = r.Method, r.URL.RequestURI()
	return m
}

func registerTyped[Req, Resp any](
	r Router, method, pattern string, fn func(context.Context, Req) (Resp, error), opts ...EndpointOption,
) {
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
	ep := s.newEndpoint(r, method, pattern, status, opts)
	ep.Fields, ep.ReqType, ep.RespType = plan.fields, reflect.TypeFor[Req](), reflect.TypeFor[Resp]()
	var invoke spi.Invoker
	if !ep.skipServerMw && len(s.invokers) > 0 {
		base := func(ctx context.Context, _ *spi.CallMeta, v any) (any, error) { return fn(ctx, v.(Req)) }
		invoke = spi.Chain(base, s.invokers...)
	}
	var reqPool sync.Pool
	if plan.hasJSONBody {
		reqPool.New = func() any { return new(Req) }
	}
	_, isDefaultCodec := s.respCodec.(jsonResponseCodec)
	ep.handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ctx, cancel := context.WithTimeout(req.Context(), cmp.Or(ep.timeout, s.timeout))
		defer cancel()
		if !isDefaultCodec || invoke != nil {
			req = req.WithContext(ctx)
		}
		withCtx := func() *http.Request {
			if isDefaultCodec && invoke == nil {
				return req.WithContext(ctx)
			}
			return req
		}
		var in Req
		if !plan.reqEmpty {
			if plan.hasJSONBody {
				inPtr := reqPool.Get().(*Req)
				var zero Req
				*inPtr = zero
				if err := bindReq(ctx, plan, req, inPtr); err != nil {
					*inPtr = zero
					reqPool.Put(inPtr)
					s.handleErr(w, withCtx(), err)
					return
				}
				in = *inPtr
				*inPtr = zero
				reqPool.Put(inPtr)
			} else {
				var localIn Req
				if err := bindReq(ctx, plan, req, &localIn); err != nil {
					s.handleErr(w, withCtx(), err)
					return
				}
				in = localIn
			}
		}
		var resp any
		var err error
		if invoke == nil {
			resp, err = fn(ctx, in)
		} else {
			resp, err = invoke(ctx, s.callMeta(ep, req), in)
		}
		if err != nil {
			s.handleErr(w, withCtx(), err)
			return
		}
		if err := s.respCodec.Encode(w, req, ep.SuccessStatus, resp); err != nil {
			s.logger.ErrorContext(ctx, "encode response failed", "request_id", RequestIDFromContext(ctx), "err", err)
			if !isCommitted(w) {
				s.failErr(w, withCtx(), contract.KindInternal, "", "internal server error", http.StatusInternalServerError)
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
	ep := s.newEndpoint(r, method, pattern, 0, opts)
	ep.raw, ep.handler = true, h
	if !ep.skipServerMw && len(s.invokers) > 0 {
		call := spi.Chain(func(ctx context.Context, _ *spi.CallMeta, in any) (any, error) {
			w, _ := ctx.Value(rawWriterKey{}).(http.ResponseWriter)
			h.ServeHTTP(w, in.(*http.Request).WithContext(ctx))
			return nil, nil
		}, s.invokers...)
		ep.handler = http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			ctx := context.WithValue(req.Context(), rawWriterKey{}, w)
			if _, err := call(ctx, s.callMeta(ep, req), req); err != nil && !isCommitted(w) {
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
		if len(ep.ErrorSpecs) > 0 {
			out[i].ErrorSpecs = slices.Clone(ep.ErrorSpecs)
		}
		out[i].Fields, out[i].Tags, out[i].Meta = slices.Clone(ep.Fields), slices.Clone(ep.Tags), maps.Clone(ep.Meta)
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
			if _, ok := contract.PrincipalFromContext(r.Context()); ok || contract.TenantFromContext(r.Context()) != "" {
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
		if !strings.HasPrefix(ep.Pattern, "/") || strings.ContainsAny(ep.Pattern, " \t") {
			errs = append(errs, fmt.Errorf("httpx: invalid route pattern %q for %s", ep.Pattern, ep.Method))
			continue
		}
		coversGet := ep.Method == http.MethodGet || ep.Method == "*"
		hasHealthz = hasHealthz || (coversGet && (ep.Pattern == "/healthz" || ep.Pattern == "/healthz/{$}"))
		hasDocs = hasDocs || (coversGet && ep.Pattern == "/docs")
		hasDocsTree = hasDocsTree || (coversGet && (ep.Pattern == "/docs/" || ep.Pattern == "/docs/{$}"))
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
			s.methods[ep.Method], pattern = struct{}{}, ep.Method+" "+pattern
		}
		if ep.hasMaxBody {
			if s.limits == nil {
				s.limits = make(map[string]int64)
			}
			s.limits[pattern] = ep.MaxBodyBytes
			if ep.MaxBodyBytes == 0 {
				s.limits[pattern] = -1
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
		for _, p := range [2]string{"/docs", "/docs/"} {
			if !hasDocsTree && (p == "/docs/" || !hasDocs) {
				s.methods[http.MethodGet] = struct{}{}
				safeHandle(s.mux, &errs, "GET "+p, wrapBuiltin(p, s.docsHandler, true))
			}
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
	switch {
	case ep.AuthScheme != "":
		if v, ok := s.namedAuth[ep.AuthScheme]; ok {
			ep.verifier = v
			return nil
		}
		return fmt.Errorf("httpx: %s %s unknown auth scheme %q", ep.Method, ep.Pattern, ep.AuthScheme)
	case s.namedAuth != nil:
		return fmt.Errorf("httpx: %s %s requires UseAuthScheme", ep.Method, ep.Pattern)
	case s.verifier == nil:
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
		s.failErr(w, r, contract.KindInvalidArgument, "METHOD_NOT_ALLOWED", "method not allowed", 405)
		return
	}
	s.failErr(w, r, contract.KindNotFound, "NOT_FOUND", "route not found", http.StatusNotFound)
}
