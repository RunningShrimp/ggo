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
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), reqStateKey{}, st)))
	})
}

func (s *Server) accessLogMw(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		sw := statusWriterPool.Get().(*statusWriter)
		sw.ResponseWriter, sw.status, sw.written, sw.committed = w, http.StatusOK, 0, false
		defer func() {
			var reqID, traceID, pat, sub string
			if st := reqStateFromContext(r.Context()); st != nil {
				reqID, traceID, pat, sub = st.requestID, st.traceID, st.routePattern, st.principal
			}
			s.logger.LogAttrs(r.Context(), slog.LevelInfo, "request",
				slog.String("request_id", reqID), slog.String("trace_id", traceID),
				slog.String("method", r.Method), slog.String("path", r.URL.Path),
				slog.String("route", pat), slog.String("principal", sub),
				slog.Int("status", sw.status), slog.Int("bytes", sw.written),
				slog.Int64("duration_ms", time.Since(start).Milliseconds()))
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
			s.logger.ErrorContext(r.Context(), "panic recovered",
				"request_id", RequestIDFromContext(r.Context()), "method", r.Method,
				"path", r.URL.Path, "panic", fmt.Sprintf("%v", rec), "stack", string(debug.Stack()))
			if !isCommitted(w) {
				s.writeError(w, r, contract.NewError(contract.KindInternal, "", "internal server error"), http.StatusInternalServerError)
			}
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
			next.ServeHTTP(w, r.WithContext(contract.ClearPrincipal(r.Context())))
			return
		}
		p, err := ep.verifier.Verify(r.Context(), r)
		if err != nil {
			if ce, _ := contract.ResolveError(err, s.errorMapper); ce.Kind() != contract.KindUnauthenticated {
				s.logger.WarnContext(r.Context(), "auth verifier error",
					"request_id", RequestIDFromContext(r.Context()), "route", ep.pattern, "cause_chain", causeChain(err))
			}
			s.writeError(w, r, contract.NewError(contract.KindUnauthenticated, "UNAUTHENTICATED", "authentication required"), http.StatusUnauthorized)
			return
		}
		if st != nil {
			st.principal = p.Subject
		}
		if ep.policy == contract.PolicyRequirePerm && !p.HasPerm(ep.perm) {
			s.logger.WarnContext(r.Context(), "permission denied",
				"request_id", RequestIDFromContext(r.Context()), "route", ep.pattern, "principal", p.Subject, "required_perm", ep.perm)
			s.writeError(w, r, contract.NewError(contract.KindForbidden, "FORBIDDEN", "forbidden"), http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(contract.ContextWithPrincipal(r.Context(), p)))
	})
}
