package httpx

import (
	"cmp"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
)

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
	extraSensitive          map[string]struct{}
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
	served, closed, built   bool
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

func serverTimeout(d time.Duration, set func(*http.Server)) Option {
	return func(s *Server) error {
		if d < 0 {
			return errors.New("httpx: negative server timeout")
		}
		set(s.srv)
		return nil
	}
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
	set := func(s *Server) { s.maxBodyBytes = n }
	return contract.CheckedOption(n > 0, "httpx: WithMaxBodyBytes must be positive", set)
}

// WithTimeout sets the default per-request timeout for typed endpoints.
func WithTimeout(d time.Duration) Option {
	set := func(s *Server) { s.timeout = d }
	return contract.CheckedOption(d >= time.Millisecond, "httpx: WithTimeout must be >= 1ms", set)
}

// WithReadHeaderTimeout sets http.Server.ReadHeaderTimeout; 0 disables it explicitly.
func WithReadHeaderTimeout(d time.Duration) Option {
	return serverTimeout(d, func(s *http.Server) {
		s.ReadHeaderTimeout = cmp.Or(d, time.Duration(-1)) // zero in net/http would inherit ReadTimeout
	})
}

// WithReadTimeout sets http.Server.ReadTimeout.
func WithReadTimeout(d time.Duration) Option {
	return serverTimeout(d, func(s *http.Server) { s.ReadTimeout = d })
}

// WithWriteTimeout sets http.Server.WriteTimeout; 0 disables it explicitly.
func WithWriteTimeout(d time.Duration) Option {
	return serverTimeout(d, func(s *http.Server) { s.WriteTimeout = d })
}

// WithIdleTimeout sets http.Server.IdleTimeout.
func WithIdleTimeout(d time.Duration) Option {
	return serverTimeout(d, func(s *http.Server) { s.IdleTimeout = d })
}

// WithListener supplies a pre-bound net.Listener instead of dialing addr in Bind.
func WithListener(ln net.Listener) Option {
	return withNonNil("WithListener", ln, func(s *Server) { s.listener = ln })
}

// WithTLSConfig configures TLS using a cloned config enforcing at least TLS 1.2.
func WithTLSConfig(cfg *tls.Config) Option {
	return func(s *Server) error {
		if cfg == nil {
			return errors.New("httpx: WithTLSConfig requires non-nil value")
		}
		if cfg.MinVersion != 0 && cfg.MinVersion < tls.VersionTLS12 {
			return errors.New("httpx: WithTLSConfig requires MinVersion >= TLS 1.2")
		}
		c := cfg.Clone()
		if c.MinVersion == 0 {
			c.MinVersion = tls.VersionTLS12
		}
		s.srv.TLSConfig = c
		return nil
	}
}

// WithH2C enables or disables unencrypted HTTP/2 alongside HTTP/1.1 and HTTPS HTTP/2.
func WithH2C(enabled bool) Option {
	return func(s *Server) error {
		p := new(http.Protocols)
		p.SetHTTP1(true)
		p.SetHTTP2(true)
		p.SetUnencryptedHTTP2(enabled)
		s.srv.Protocols = p
		return nil
	}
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
		if hn := strings.ToLower(strings.TrimSpace(scheme.HeaderName)); hn != "" && !isSensitiveHeader(hn) {
			if s.extraSensitive == nil {
				s.extraSensitive = make(map[string]struct{})
			}
			s.extraSensitive[hn] = struct{}{}
		}
		return nil
	}
}

// WithErrorMapper sets a custom error mapper consulted by contract.ResolveError.
func WithErrorMapper(m contract.ErrorMapper) Option {
	return func(s *Server) error { s.errorMapper = m; return nil }
}

// WithTraceExtractor configures trace ID extraction from request context.
func WithTraceExtractor(f spi.TraceExtractor) Option {
	return func(s *Server) error { s.traceExtractor = f; return nil }
}

// WithDocsEnabled toggles mounting of /docs and /docs/ when a docs handler is set.
func WithDocsEnabled(v bool) Option { return func(s *Server) error { s.docsEnabled = v; return nil } }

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
		srv: &http.Server{ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second,
			WriteTimeout: -1, IdleTimeout: 60 * time.Second},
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

// ServeHTTP builds the server on first call and dispatches r.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if err := s.Build(); err != nil {
		s.logger.ErrorContext(r.Context(), "httpx build failed", "err", err)
		s.failErr(w, r, contract.KindInternal, "SERVICE_MISCONFIGURED", "service misconfigured", 500)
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
		attrs := []slog.Attr{slog.String("request_id", RequestIDFromContext(r.Context())),
			slog.String("trace_id", s.resolveTraceID(r)), slog.String("method", r.Method),
			slog.String("path", r.URL.Path), slog.Int("status", status), slog.String("code", ce.Code())}
		if status >= 500 || status == 499 {
			attrs = append(attrs, slog.String("cause_chain", causeChain(err)))
		}
		s.logger.LogAttrs(r.Context(), ce.LogLevel(), "request error", attrs...)
	}
	s.writeError(w, r, ce, status)
}

func (s *Server) failErr(
	w http.ResponseWriter, r *http.Request, kind contract.ErrorKind, code, msg string, status int,
) {
	s.writeError(w, r, contract.NewError(kind, code, msg), status)
}

func (s *Server) writeError(w http.ResponseWriter, r *http.Request, ce *contract.Error, status int) {
	reqID, traceID := RequestIDFromContext(r.Context()), s.resolveTraceID(r)
	if err := s.errCodec.EncodeError(w, r, ce, status, reqID, traceID); err != nil {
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
	ln, err := s.listener, error(nil)
	if ln == nil {
		if ln, err = net.Listen("tcp", s.addr); err != nil {
			return host.EndpointAddr{}, err
		}
	}
	baseCtx, cancelBase := context.WithCancel(context.WithoutCancel(ctx))
	s.cancelBase = cancelBase
	s.ln, s.served, s.closed, s.srv.Handler = ln, false, false, s.handler
	s.srv.BaseContext = func(net.Listener) context.Context { return baseCtx }
	if s.srv.WriteTimeout < 0 {
		maxTimeout := s.timeout
		for _, ep := range s.endpoints {
			maxTimeout = max(maxTimeout, ep.timeout)
		}
		s.srv.WriteTimeout = maxTimeout + 5*time.Second
	}
	if s.srv.TLSConfig != nil {
		return host.EndpointAddr{Protocol: "https", Addr: ln.Addr().String()}, nil
	}
	return host.EndpointAddr{Protocol: "http", Addr: ln.Addr().String()}, nil
}

// Serve accepts incoming connections until Drain closes the listener or ctx is canceled.
func (s *Server) Serve(ctx context.Context) error {
	if ctx == nil {
		return errors.New("httpx: nil context")
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	ln, srv, cancelBase := s.ln, s.srv, s.cancelBase
	if ln == nil || srv == nil {
		s.mu.Unlock()
		return errors.New("httpx: Serve called before Bind")
	}
	if s.served {
		s.mu.Unlock()
		return errors.New("httpx: Serve already called")
	}
	s.served = true
	s.mu.Unlock()
	if cancelBase != nil {
		defer context.AfterFunc(ctx, cancelBase)()
	}
	err := error(nil)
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
	s.closed = true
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
	_ = ln.Close()
	return err
}
