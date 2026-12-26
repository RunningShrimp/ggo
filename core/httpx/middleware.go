package httpx

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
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

var statusWriterPool = sync.Pool{New: func() any { return new(statusWriter) }}

type statusWriter struct {
	http.ResponseWriter
	status    int
	written   int
	committed bool
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
func (w *statusWriter) Committed() bool             { return w.committed }

func (w *statusWriter) FlushError() error {
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if !errors.Is(err, http.ErrNotSupported) && !w.committed {
		w.status = http.StatusOK
		w.committed = true
	}
	return err
}

func (w *statusWriter) WriteHeader(code int) {
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	if !w.committed {
		w.status = code
		w.committed = true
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

func (s *Server) basePipeline(next http.Handler) http.Handler {
	h := chainMiddleware(next, s.preAuthMws)
	h = s.maxBodyMw(h)
	h = securityHeadersMw(h)
	h = s.recoverMw(h)
	h = s.accessLogMw(h)
	return s.requestIDMw(h)
}

func (s *Server) requestIDMw(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := newRequestID()
		var tid string
		if s.traceExtractor != nil {
			tid, _ = s.traceExtractor(r.Context())
		}
		if tid == "" {
			tid, _, _ = ParseTraceparent(r.Header.Get("Traceparent"))
		}
		w.Header().Set("X-Request-Id", id)
		st := &reqState{requestID: id, traceID: tid}
		next.ServeHTTP(w, r.WithContext(withReqState(r.Context(), st)))
	})
}

func (s *Server) accessLogMw(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := statusWriterPool.Get().(*statusWriter)
		sw.ResponseWriter = w
		sw.status = http.StatusOK
		sw.written = 0
		sw.committed = false
		defer func() {
			st := reqStateFromContext(r.Context())
			var reqID, traceID, pat, sub string
			if st != nil {
				reqID, traceID, pat, sub = st.requestID, st.traceID, st.routePattern, st.principal
			}
			s.logger.LogAttrs(r.Context(), slog.LevelInfo, "request",
				slog.String("request_id", reqID),
				slog.String("trace_id", traceID),
				slog.String("method", r.Method),
				slog.String("path", r.URL.Path),
				slog.String("route", pat),
				slog.String("principal", sub),
				slog.Int("status", sw.status),
				slog.Int("bytes", sw.written),
				slog.Int64("duration_ms", time.Since(start).Milliseconds()),
			)
			sw.ResponseWriter = nil
			statusWriterPool.Put(sw)
		}()
		next.ServeHTTP(sw, r)
	})
}

func (s *Server) recoverMw(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			rec := recover()
			if rec == nil {
				return
			}
			if rec == http.ErrAbortHandler {
				panic(rec)
			}
			reqID := RequestIDFromContext(r.Context())
			s.logger.ErrorContext(r.Context(), "panic recovered",
				"request_id", reqID, "method", r.Method, "path", r.URL.Path,
				"panic", fmt.Sprintf("%v", rec), "stack", string(debug.Stack()))
			if isCommitted(w) {
				return
			}
			s.writeError(w, r, contract.NewError(contract.KindInternal, "", "internal server error"), http.StatusInternalServerError)
		}()
		next.ServeHTTP(w, r)
	})
}

func securityHeadersMw(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

func (s *Server) maxBodyMw(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body != nil && r.Body != http.NoBody && s.maxBodyBytes > 0 {
			r.Body = http.MaxBytesReader(w, r.Body, s.maxBodyBytes)
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) authGate(ep *endpoint, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st := reqStateFromContext(r.Context())
		if st != nil {
			st.routePattern = ep.pattern
		}
		if ep.policy == contract.PolicyPublic {
			if _, had := contract.PrincipalFromContext(r.Context()); had {
				r = r.WithContext(contract.ContextWithPrincipal(r.Context(), contract.Principal{}))
			}
			next.ServeHTTP(w, r)
			return
		}
		p, err := ep.verifier.Verify(r.Context(), r)
		if err != nil {
			ce, _ := contract.ResolveError(err, s.errorMapper)
			if ce.Kind() != contract.KindUnauthenticated {
				s.logger.WarnContext(r.Context(), "auth verifier error",
					"request_id", RequestIDFromContext(r.Context()),
					"route", ep.pattern,
					"cause_chain", err.Error())
			}
			s.writeError(w, r, contract.NewError(contract.KindUnauthenticated, "UNAUTHENTICATED", "authentication required"), http.StatusUnauthorized)
			return
		}
		if ep.policy == contract.PolicyRequirePerm && !p.HasPerm(ep.perm) {
			s.logger.WarnContext(r.Context(), "permission denied",
				"request_id", RequestIDFromContext(r.Context()),
				"route", ep.pattern,
				"principal", p.Subject,
				"required_perm", ep.perm)
			s.writeError(w, r, contract.NewError(contract.KindForbidden, "FORBIDDEN", "forbidden"), http.StatusForbidden)
			return
		}
		if st != nil {
			st.principal = p.Subject
		}
		r = r.WithContext(contract.ContextWithPrincipal(r.Context(), p))
		next.ServeHTTP(w, r)
	})
}
