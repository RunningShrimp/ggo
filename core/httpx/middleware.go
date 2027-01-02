package httpx

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
)

// Middleware wraps an http.Handler.
type Middleware func(http.Handler) http.Handler

func chainMiddleware(h http.Handler, mws []Middleware) http.Handler {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}

var (
	statusWriterPool = sync.Pool{New: func() any { return new(statusWriter) }}
	securityHeaders  = [3]string{"nosniff", "DENY", "no-referrer"}
)

type statusWriter struct {
	http.ResponseWriter
	status    int
	written   int
	committed bool
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *statusWriter) Committed() bool             { return w.committed }
func (w *statusWriter) Flush()                      { _ = w.FlushError() }

func (w *statusWriter) FlushError() error {
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if !errors.Is(err, http.ErrNotSupported) && !w.committed {
		w.status, w.committed = http.StatusOK, true
	}
	return err
}

func (w *statusWriter) WriteHeader(code int) {
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	if !w.committed {
		w.status, w.committed = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.committed {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(b)
	w.written += n
	return n, err
}

func isCommitted(w http.ResponseWriter) bool {
	type committer interface{ Committed() bool }
	for {
		if c, ok := w.(committer); ok {
			return c.Committed()
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return false
		}
		w = u.Unwrap()
	}
}

func causeChain(err error) string {
	var b strings.Builder
	for cur := err; cur != nil; cur = errors.Unwrap(cur) {
		if b.Len() > 0 {
			b.WriteString(" -> ")
		}
		b.WriteString(cur.Error())
	}
	return b.String()
}

func (s *Server) basePipeline(next http.Handler) http.Handler {
	pre := chainMiddleware(s.syncTraceMw(next), s.preAuthMws)
	if s.traceExtractor != nil && len(s.preAuthMws) > 0 {
		mws := make([]Middleware, 0, len(s.preAuthMws)*2)
		for _, mw := range s.preAuthMws {
			mws = append(mws, mw, s.syncTraceMw)
		}
		pre = chainMiddleware(next, mws)
	}
	guarded := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h["X-Content-Type-Options"] = securityHeaders[0:1:1]
		h["X-Frame-Options"] = securityHeaders[1:2:2]
		h["Referrer-Policy"] = securityHeaders[2:3:3]
		if r.Body != nil && r.Body != http.NoBody {
			limit := s.maxBodyBytes
			if s.limits != nil {
				_, pattern := s.mux.Handler(r)
				if n, ok := s.limits[pattern]; ok {
					limit = n
				}
			}
			if limit > 0 {
				r.Body = http.MaxBytesReader(w, r.Body, limit)
			}
		}
		pre.ServeHTTP(w, r)
	})
	return s.requestIDMw(s.accessLogMw(s.recoverMw(guarded)))
}

func (s *Server) extractTrace(ctx context.Context) string {
	if s.traceExtractor != nil {
		if tid, _ := s.traceExtractor(ctx); tid != "" {
			return tid
		}
	}
	return ""
}

func (s *Server) requestIDMw(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, tid := newRequestID(), s.extractTrace(r.Context())
		if tid == "" {
			tid, _, _ = ParseTraceparent(r.Header.Get("Traceparent"))
		}
		w.Header().Set("X-Request-Id", id)
		st := reqStatePool.Get().(*reqState)
		st.mu.Lock()
		st.requestID, st.traceID, st.routePattern, st.principal = id, tid, "", ""
		st.mu.Unlock()
		defer func() {
			st.mu.Lock()
			st.requestID, st.traceID, st.routePattern, st.principal = "", "", "", ""
			st.mu.Unlock()
			reqStatePool.Put(st)
		}()
		ctx := contract.ContextWithRequestID(r.Context(), id)
		if tid != "" {
			ctx = contract.ContextWithTraceID(ctx, tid)
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, reqStateKey{}, st)))
	})
}

// Refresh after tracing middleware creates a root span. Outer logging and
// recovery retain the original request and read the shared request state.
func (s *Server) syncTraceMw(next http.Handler) http.Handler {
	if s.traceExtractor == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := reqStateFromContext(r.Context())
		if tid := s.extractTrace(r.Context()); tid != "" && st != nil {
			st.mu.Lock()
			changed := st.traceID != tid
			st.traceID = tid
			st.mu.Unlock()
			if changed {
				r = r.WithContext(contract.ContextWithTraceID(r.Context(), tid))
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) resolveTraceID(r *http.Request) string {
	if st := reqStateFromContext(r.Context()); st != nil {
		st.mu.RLock()
		tid := st.traceID
		st.mu.RUnlock()
		if tid != "" {
			return tid
		}
	}
	if tid := s.extractTrace(r.Context()); tid != "" {
		return tid
	}
	tid, _, _ := ParseTraceparent(r.Header.Get("Traceparent"))
	return tid
}

func (s *Server) accessLogMw(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		logEnabled := s.logger.Enabled(r.Context(), slog.LevelInfo)
		var start time.Time
		if logEnabled {
			start = time.Now()
		}
		sw := statusWriterPool.Get().(*statusWriter)
		sw.ResponseWriter, sw.status, sw.written, sw.committed = w, http.StatusOK, 0, false
		aborted := true
		defer func() {
			if logEnabled {
				status := sw.status
				if aborted && !sw.committed {
					status = 0
				}
				var reqID, traceID, pat, sub string
				if st := reqStateFromContext(r.Context()); st != nil {
					st.mu.RLock()
					reqID, traceID, pat, sub = st.requestID, st.traceID, st.routePattern, st.principal
					st.mu.RUnlock()
				}
				s.logger.LogAttrs(r.Context(), slog.LevelInfo, "request",
					slog.String("request_id", reqID), slog.String("trace_id", traceID),
					slog.String("method", r.Method), slog.String("path", r.URL.Path),
					slog.String("route", pat), slog.String("principal", sub),
					slog.Int("status", status), slog.Int("bytes", sw.written),
					slog.Int64("duration_ms", time.Since(start).Milliseconds()))
			}
			sw.ResponseWriter = nil
			statusWriterPool.Put(sw)
		}()
		next.ServeHTTP(sw, r)
		aborted = false
	})
}

func (s *Server) recoverMw(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			if err, ok := rec.(error); ok && errors.Is(err, http.ErrAbortHandler) {
				panic(rec)
			}
			s.logger.ErrorContext(r.Context(), "panic recovered",
				"request_id", RequestIDFromContext(r.Context()), "trace_id", s.resolveTraceID(r), "method", r.Method,
				"path", r.URL.Path, "panic", fmt.Sprintf("%v", rec), "stack", string(debug.Stack()))
			if !isCommitted(w) {
				s.failErr(w, r, contract.KindInternal, "", "internal server error", http.StatusInternalServerError)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func (s *Server) authGate(ep *endpoint, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := reqStateFromContext(r.Context())
		if st != nil {
			st.mu.Lock()
			st.routePattern = ep.Pattern
			st.mu.Unlock()
		}
		if ep.Policy == contract.PolicyPublic {
			if _, ok := contract.PrincipalFromContext(r.Context()); ok || contract.TenantFromContext(r.Context()) != "" {
				r = r.WithContext(contract.ClearPrincipal(r.Context()))
			}
			next.ServeHTTP(w, r)
			return
		}
		p, err := ep.verifier.Verify(r.Context(), r)
		if err != nil {
			ce, status := contract.ResolveError(err, s.errorMapper)
			if ce.Kind() != contract.KindUnauthenticated {
				s.logger.WarnContext(r.Context(), "auth verifier error",
					"request_id", RequestIDFromContext(r.Context()), "route", ep.Pattern, "cause_chain", causeChain(err))
			}
			switch {
			case status == http.StatusGatewayTimeout:
				s.failErr(w, r, contract.KindUnavailable, "GATEWAY_TIMEOUT", "gateway timeout", status)
			case status == 499 && ce.Code() == "REQUEST_CANCELED":
				s.failErr(w, r, contract.KindUnknown, "REQUEST_CANCELED", "request canceled", 499)
			case ce.Kind() == contract.KindUnavailable:
				s.failErr(w, r, contract.KindUnavailable, ce.Kind().DefaultCode(), "service unavailable", 503)
			default:
				s.failErr(w, r, contract.KindUnauthenticated, "UNAUTHENTICATED", "authentication required", 401)
			}
			return
		}
		if st != nil {
			st.mu.Lock()
			st.principal = p.Subject
			st.mu.Unlock()
		}
		if ep.Policy == contract.PolicyRequirePerm && !p.HasPerm(ep.Perm) {
			s.logger.WarnContext(r.Context(), "permission denied",
				"request_id", RequestIDFromContext(r.Context()), "route", ep.Pattern,
				"principal", p.Subject, "required_perm", ep.Perm)
			s.writeError(w, r, contract.NewError(contract.KindForbidden, "FORBIDDEN", "forbidden"), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(contract.ContextWithPrincipal(r.Context(), p)))
	})
}
