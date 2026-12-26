package core

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestPrincipalRolesAndPerms(t *testing.T) {
	p := Principal{
		Subject: "svc-a",
		Roles:   []string{"admin", "reader"},
		Perms:   map[string]struct{}{"orders:write": {}},
	}
	if !p.HasRole("admin") || p.HasRole("writer") {
		t.Fatal("HasRole mismatch")
	}
	if !p.HasPerm("orders:write") || p.HasPerm("orders:read") {
		t.Fatal("HasPerm mismatch")
	}
}

func TestContextAccessors(t *testing.T) {
	a, r := testApp(t)
	type req struct {
		ID string `bind:"path:id"`
	}
	Get(r, "/users/{id}", func(c *Context, q *req) (*Empty, error) {
		if c.Request().Method != http.MethodGet {
			t.Error("Request() must expose the raw request")
		}
		if c.ResponseHeader() == nil {
			t.Error("ResponseHeader() must not be nil inside a request")
		}
		if c.PathValue("id") != "9" {
			t.Errorf("PathValue = %q", c.PathValue("id"))
		}
		c.ResponseHeader().Set("X-From-Handler", "1")
		return nil, nil
	}, Public())
	rec := doReq(t, a.Handler(), http.MethodGet, "/users/9", nil, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-From-Handler") != "1" {
		t.Fatal("custom response header lost")
	}
}

func TestContextPoolReset(t *testing.T) {
	c := acquireContext()
	c.ctx = context.Background()
	c.req = httptest.NewRequest("GET", "/", nil)
	c.requestID = "req_x"
	c.traceID = "trace"
	c.principal = Principal{Subject: "u"}
	c.hasPrincipal = true
	releaseContext(c)

	c2 := acquireContext() // 池可能复用同一对象
	if c2.ctx != nil || c2.req != nil || c2.requestID != "" || c2.traceID != "" ||
		c2.hasPrincipal || c2.principal.Subject != "" {
		t.Fatalf("pool reset protocol broken: %+v", c2)
	}
	releaseContext(c2)
}

func TestNewRequestIDFormat(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 100; i++ {
		id := newRequestID()
		if !strings.HasPrefix(id, "req_") || len(id) != len("req_")+24 {
			t.Fatalf("bad id format: %q", id)
		}
		if seen[id] {
			t.Fatalf("duplicate request id %q", id)
		}
		seen[id] = true
	}
}

func TestTraceIDFromTraceparent(t *testing.T) {
	valid := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	cases := []struct {
		tp   string
		want string
	}{
		{"", ""},
		{valid, "4bf92f3577b34da6a3ce929d0e0e4736"},
		{"00-short-00f067aa0ba902b7-01", ""},
		{"00-ZZZ92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01", ""}, // 非十六进制
		{"a-b-c-d-e-f", ""},                                             // 超过 4 段
		{"one", ""},
	}
	for _, tc := range cases {
		r := httptest.NewRequest("GET", "/", nil)
		if tc.tp != "" {
			r.Header.Set("traceparent", tc.tp)
		}
		if got := traceIDFromRequest(r); got != tc.want {
			t.Errorf("traceparent %q → %q want %q", tc.tp, got, tc.want)
		}
	}
}

func TestRequestIDFromContext(t *testing.T) {
	if got := requestIDFromContext(nil); got != "" {
		t.Fatalf("nil ctx = %q", got)
	}
	ctx := contextWithRequestID(context.Background(), "req_abc")
	if got := requestIDFromContext(ctx); got != "req_abc" {
		t.Fatalf("ctx = %q", got)
	}
	if got := requestIDFromContext(context.Background()); got != "" {
		t.Fatalf("plain ctx = %q", got)
	}
}

func TestTraceparentEndToEnd(t *testing.T) {
	a, r := testApp(t)
	var gotTrace string
	Get(r, "/t", func(c *Context, q *Empty) (*Empty, error) {
		gotTrace = c.TraceID()
		return nil, nil
	}, Public())
	doReq(t, a.Handler(), http.MethodGet, "/t", nil,
		map[string]string{"traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"})
	if gotTrace != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("trace id = %q", gotTrace)
	}
}

func TestContextWithPrincipalOverrideDoesNotMutateParent(t *testing.T) {
	base := contextWithRequestID(context.Background(), "req_override")
	parent := ContextWithPrincipal(base, Principal{Subject: "alice"})

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			wantChild := fmt.Sprintf("child-%d", n)
			child := ContextWithPrincipal(parent, Principal{Subject: wantChild})
			if p, ok := PrincipalFromContext(child); !ok || p.Subject != wantChild {
				t.Errorf("child principal = (%+v, %v), want %q", p, ok, wantChild)
			}
			if p, ok := PrincipalFromContext(parent); !ok || p.Subject != "alice" {
				t.Errorf("parent principal mutated = (%+v, %v), want alice", p, ok)
			}
		}(i)
	}
	wg.Wait()

	if p, ok := PrincipalFromContext(parent); !ok || p.Subject != "alice" {
		t.Fatalf("parent principal after overrides = (%+v, %v), want alice", p, ok)
	}
	if id := requestIDFromContext(ContextWithPrincipal(parent, Principal{Subject: "bob"})); id != "req_override" {
		t.Fatalf("request id lost on override: %q", id)
	}
}

func TestContextWithPrincipalPublicParentImmutable(t *testing.T) {
	parent := contextWithRequestID(context.Background(), "req_public")

	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			wantChild := fmt.Sprintf("child-%d", n)
			child := ContextWithPrincipal(parent, Principal{Subject: wantChild})
			if p, ok := PrincipalFromContext(child); !ok || p.Subject != wantChild {
				t.Errorf("child principal = (%+v, %v), want %q", p, ok, wantChild)
			}
			if p, ok := PrincipalFromContext(parent); ok {
				t.Errorf("public parent context mutated with principal %+v", p)
			}
		}(i)
	}
	wg.Wait()

	if p, ok := PrincipalFromContext(parent); ok {
		t.Fatalf("public parent context after concurrent child derivations = (%+v, %v), want false", p, ok)
	}
	if id := requestIDFromContext(ContextWithPrincipal(parent, Principal{Subject: "bob"})); id != "req_public" {
		t.Fatalf("request id lost: %q", id)
	}
}
