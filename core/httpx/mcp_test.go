package httpx_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
)

func TestExposeMCPToolBuild(t *testing.T) {
	fn := func(context.Context, httpx.Empty) (httpx.Empty, error) { return httpx.Empty{}, nil }
	for _, tc := range []struct {
		name, desc string
		dup, raw   bool
	}{
		{"No", "ok", false, false}, {"x-y", "ok", false, false}, {"", "d", false, false}, {strings.Repeat("a", 65), "d", false, false},
		{"foo", "  ", false, false}, {"foo", "desc", true, false}, {"foo", "desc", false, true},
	} {
		s, _ := httpx.New()
		opt := httpx.WithExposeMCPTool(tc.name, tc.desc)
		if tc.raw {
			s.Raw("GET", "/x", http.NotFoundHandler(), httpx.Public(), opt)
		} else {
			httpx.Get(s, "/x", fn, httpx.Public(), opt)
		}
		if tc.dup {
			httpx.Get(s, "/y", fn, httpx.Public(), opt)
		}
		if err := s.Build(); err == nil {
			t.Errorf("accepted %+v", tc)
		}
	}
	s, _ := httpx.New()
	httpx.Get(s, "/private", fn, httpx.RequireAuth(), httpx.WithExposeMCPTool("private", "requires verifier"))
	if _, ok := s.EndpointInvoker("GET", "/private"); ok || s.Build() == nil {
		t.Fatal("missing verifier")
	}
}

func TestExposeMCPToolPipeline(t *testing.T) {
	type input struct {
		ID    int    `path:"id" validate:"required"`
		Mode  string `query:"mode" validate:"required"`
		Count int    `json:"count" validate:"required"`
	}
	var calls, post int
	var got *spi.CallMeta
	s, err := httpx.New(httpx.WithAuthVerifier(stubVerifier{func(ctx context.Context, r *http.Request) (contract.Principal, error) {
		if _, ok := contract.PrincipalFromContext(ctx); ok {
			t.Error("caller identity survived")
		}
		if r.Header.Get("Authorization") == "" {
			return contract.Principal{}, errors.New("no credentials")
		}
		return contract.Principal{Subject: "trusted", Perms: map[string]struct{}{r.Header.Get("Authorization"): {}}}, nil
	}}), httpx.WithPostAuthMiddleware(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			post++
			if r.Header.Get("X-Limit") == "deny" {
				w.WriteHeader(429)
				return
			}
			next.ServeHTTP(w, r)
		})
	}), httpx.WithInvokerMiddleware(func(next spi.Invoker) spi.Invoker {
		return func(ctx context.Context, m *spi.CallMeta, in any) (any, error) { got = m; return next(ctx, m, in) }
	}))
	if err != nil {
		t.Fatal(err)
	}
	httpx.Post(s, "/order/{id}", func(ctx context.Context, in input) (int, error) {
		calls++
		if in.Count == 2 {
			panic("internal data")
		}
		p, ok := contract.PrincipalFromContext(ctx)
		if !ok || p.Subject != "trusted" || in.ID != 5 || in.Mode != "one" {
			t.Error(in, p)
		}
		if _, ok := ctx.Deadline(); !ok {
			t.Error("no deadline")
		}
		return in.Count, nil
	}, httpx.RequirePerm("write"), httpx.WithExposeMCPTool("order_1", "order"), httpx.MaxBodyBytes(30))
	httpx.Get(s, "/order/5", func(context.Context, httpx.Empty) (int, error) { return 1, nil }, httpx.Public())
	if _, ok := s.EndpointInvoker("GET", "/order/5"); ok {
		t.Fatal("unmarked tool")
	}
	s.Endpoints()[0].MCPTool.Name = "mutated"
	invoke, ok := s.EndpointInvoker("POST", "/order/{id}")
	if !ok {
		t.Fatal("missing tool")
	}
	s.Mount("/after/", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(202) }), httpx.Public())
	w := httptest.NewRecorder()
	s.ServeHTTP(w, httptest.NewRequest("POST", "/after/", nil))
	if w.Code != 202 {
		t.Fatal("lookup froze server")
	}
	if post != 1 {
		t.Fatal("mount skipped middleware")
	}
	post = 0
	fake := contract.Principal{Subject: "fake", Perms: map[string]struct{}{"write": {}}}
	for _, tc := range []struct {
		auth, body, limit string
		status            int
	}{
		{"", "{}", "", 401}, {"read", "{}", "", 403}, {"write", "{}", "deny", 429}, {"write", "{}", "", 422}, {"write", strings.Repeat(" ", 31) + "{}", "", 413}, {"write", `{"count":2}`, "", 500}, {"write", `{"count":1}`, "", 200},
	} {
		meta := &spi.CallMeta{Principal: fake, HasPrincipal: true, Operation: "fake", TraceParent: "parent", Metadata: map[string]string{"authorization": tc.auth, ":path.id": "5", ":query": "mode=one", "x-limit": tc.limit}}
		out, err := invoke(contract.ContextWithPrincipal(t.Context(), fake), meta, []byte(tc.body))
		if tc.status == 200 {
			if err != nil || strings.TrimSpace(string(out.(json.RawMessage))) != "1" {
				t.Fatal(out, err)
			}
		} else if e, ok := errors.AsType[interface {
			error
			HTTPStatus() int
		}](err); !ok || e.HTTPStatus() != tc.status || strings.Contains(err.Error(), "internal data") {
			t.Fatalf("want %d got %v", tc.status, err)
		}
	}
	if calls != 2 || post != 5 || got == nil || got.Transport != "mcp" || got.Operation != "order_1" || !got.HasPrincipal || got.Principal.Subject != "trusted" || got.TraceParent != "parent" || got.Metadata[":path"] != "/order/5?mode=one" {
		t.Fatal(calls, post, got)
	}
}
