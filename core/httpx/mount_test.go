package httpx_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
)

func TestHTTPXMountAuthPolicyAndBodyLimitEnforcement(t *testing.T) {
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			var tooBig *http.MaxBytesError
			if !errors.As(err, &tooBig) {
				t.Error(err)
			}
			w.WriteHeader(413)
			return
		}
		w.WriteHeader(204)
	})
	for _, tc := range []struct {
		name, path string
		h          http.Handler
		opts       []httpx.EndpointOption
	}{
		{"policy", "/api/", handler, nil}, {"missing path", "", handler, []httpx.EndpointOption{httpx.Public()}},
		{"nil", "/api/", http.HandlerFunc(nil), []httpx.EndpointOption{httpx.Public()}},
		{"negative limit", "/api/", handler, []httpx.EndpointOption{httpx.Public(), httpx.MaxBodyBytes(-1)}},
		{"method injection", "GET /api/", handler, []httpx.EndpointOption{httpx.Public()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := httpx.New()
			s.Mount(tc.path, tc.h, tc.opts...)
			if s.Build() == nil {
				t.Fatal("invalid mount accepted")
			}
		})
	}
	s, err := httpx.New(httpx.WithMaxBodyBytes(2), httpx.WithAuthVerifier(stubVerifier{fn: func(_ context.Context, r *http.Request) (contract.Principal, error) {
		if r.Header.Get("Authorization") != "ok" {
			return contract.Principal{}, errors.New("denied")
		}
		return contract.Principal{Subject: "verified"}, nil
	}}))
	if err != nil {
		t.Fatal(err)
	}
	g := s.Group("/api")
	var calls int
	g.UsePostAuth(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			calls++
			if p, ok := contract.PrincipalFromContext(r.Context()); !ok || p.Subject != "verified" {
				t.Errorf("principal %+v", p)
			}
			next.ServeHTTP(w, r)
		})
	})
	g.Group("/v1").Mount("/svc/", handler, httpx.RequireAuth(), httpx.MaxBodyBytes(4), httpx.WithSummary("service"), httpx.WithTags("rpc"), httpx.WithEndpointMeta("x-channel", "rpc"))
	s.Mount("/pub/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := contract.PrincipalFromContext(r.Context()); ok {
			t.Error("public principal leaked")
		}
		handler.ServeHTTP(w, r)
	}), httpx.Public())
	if err = s.Build(); err != nil {
		t.Fatal(err)
	}
	ep := s.Endpoints()[0]
	if ep.Method != "*" || ep.Pattern != "/api/v1/svc/" || ep.Summary != "service" || ep.Tags[0] != "rpc" || ep.Meta["x-channel"] != "rpc" || ep.MaxBodyBytes != 4 {
		t.Fatalf("meta %+v", ep)
	}
	ep.Tags[0] = "mutated"
	delete(ep.Meta, "x-channel")
	if fresh := s.Endpoints()[0]; fresh.Tags[0] != "rpc" || fresh.Meta["x-channel"] != "rpc" {
		t.Fatal("aliased metadata")
	}
	for _, tc := range []struct {
		method, path, auth, body string
		status                   int
	}{
		{"GET", "/api/v1/svc/f", "", "", 401}, {"OPTIONS", "/api/v1/svc/f", "", "", 401}, {"POST", "/api/v1/svc/f", "ok", "1234", 204}, {"PUT", "/api/v1/svc/f", "ok", "12345", 413}, {"DELETE", "/pub/f", "", "123", 413},
	} {
		req := httptest.NewRequestWithContext(contract.ContextWithPrincipal(t.Context(), contract.Principal{Subject: "stale"}), tc.method, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", tc.auth)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Errorf("%s %s: got %d want %d", tc.method, tc.path, w.Code, tc.status)
		}
	}
	if calls != 2 {
		t.Fatalf("post auth calls %d", calls)
	}
}

type badFlush struct{ *httptest.ResponseRecorder }

func (badFlush) FlushError() error { return io.ErrClosedPipe }
func TestWriteSSECancelAndCRLFRejection(t *testing.T) {
	for _, ev := range []httpx.SSEEvent{{ID: "bad\n"}, {Event: "bad\r"}} {
		src := make(chan httpx.SSEEvent, 1)
		src <- ev
		close(src)
		w := httptest.NewRecorder()
		if err := httpx.WriteSSE(t.Context(), w, src); err == nil || w.Body.Len() != 0 {
			t.Fatal("unsafe event emitted")
		}
	}
	src := make(chan httpx.SSEEvent, 1)
	src <- httpx.SSEEvent{ID: "1", Event: "ok", Data: "a\r\nb\rc", Retry: time.Second}
	close(src)
	w := httptest.NewRecorder()
	if err := httpx.WriteSSE(t.Context(), w, src); err != nil || !w.Flushed || w.Header().Get("X-Accel-Buffering") != "no" || !strings.HasPrefix(w.Header().Get("Content-Type"), "text/event-stream") || w.Body.String() != "id: 1\nevent: ok\nretry: 1000\ndata: a\ndata: b\ndata: c\n\n" {
		t.Fatalf("frame %q %v", w.Body, err)
	}
	src = make(chan httpx.SSEEvent, 1)
	src <- httpx.SSEEvent{Data: "x"}
	close(src)
	if err := httpx.WriteSSE(t.Context(), badFlush{httptest.NewRecorder()}, src); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
}
func TestHTTPXMountAuthAndSSECancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s, _ := httpx.New(httpx.WithWriteTimeout(0))
	var got error
	s.Mount("/events/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		got = httpx.WriteSSE(r.Context(), w, make(chan httpx.SSEEvent))
	}), httpx.Public())
	s.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, "GET", "/events/sub", nil))
	if !errors.Is(got, context.Canceled) {
		t.Fatal(got)
	}
}

type stalledSSEWriter struct {
	*httptest.ResponseRecorder
	cancel  context.CancelFunc
	expired chan struct{}
}

func (w stalledSSEWriter) SetWriteDeadline(t time.Time) error {
	if t.IsZero() {
		return nil
	}
	close(w.expired)
	return nil
}
func (w stalledSSEWriter) Write(p []byte) (int, error) {
	w.cancel()
	select {
	case <-w.expired:
		return 0, context.Canceled
	case <-time.After(time.Second):
		return 0, errors.New("write stayed blocked")
	}
}
func TestWriteSSEInterruptsBlockedWrite(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	w := stalledSSEWriter{httptest.NewRecorder(), cancel, make(chan struct{})}
	src := make(chan httpx.SSEEvent, 1)
	src <- httpx.SSEEvent{Data: "frame"}
	if err := httpx.WriteSSE(ctx, w, src); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestPublicRouteAllocationBudget(t *testing.T) {
	s, err := httpx.New()
	if err != nil {
		t.Fatal(err)
	}
	s.Raw("GET", "/public", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }), httpx.Public())
	req := httptest.NewRequest("GET", "/public", nil)
	rec := httptest.NewRecorder()
	allocs := testing.AllocsPerRun(100, func() {
		clear(rec.Header())
		rec.Code = 0
		s.ServeHTTP(rec, req)
	})
	if allocs > 8 {
		t.Fatalf("public request allocated %.0f times, want <=8", allocs)
	}
}
