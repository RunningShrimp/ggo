package testkit

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
)

type orderReq struct {
	ID   string `path:"id" json:"-"`
	Note string `json:"note"`
}

type orderResp struct {
	ID   string `json:"id"`
	Note string `json:"note"`
}

type createReq struct {
	Note string `json:"note"`
}

type whoamiResp struct {
	Subject string   `json:"subject"`
	Tenant  string   `json:"tenant"`
	Roles   []string `json:"roles"`
	CtxVal  string   `json:"ctx_val"`
}

type ctxTestKey struct{}

func registerOrderRoutes(s *httpx.Server) {
	httpx.Get(s, "/orders/{id}",
		func(_ context.Context, req orderReq) (orderResp, error) {
			return orderResp{ID: req.ID, Note: "n"}, nil
		}, httpx.Public())

	httpx.Get(s, "/auth/ping",
		func(ctx context.Context, _ httpx.Empty) (whoamiResp, error) {
			p, _ := contract.PrincipalFromContext(ctx)
			v, _ := ctx.Value(ctxTestKey{}).(string)
			return whoamiResp{Subject: p.Subject, Tenant: p.Tenant, Roles: p.Roles, CtxVal: v}, nil
		}, httpx.RequireAuth())

	httpx.Post(s, "/orders",
		func(_ context.Context, req createReq) (orderResp, error) {
			return orderResp{ID: "new", Note: req.Note}, nil
		}, httpx.RequirePerm("orders:write"))

	httpx.Get(s, "/drift/{id}",
		func(_ context.Context, _ orderReq) (orderResp, error) {
			return orderResp{}, contract.NewError(contract.KindConflict, "UNDECLARED_X", "boom")
		}, httpx.Public(), httpx.Errors(contract.ErrorSpec{Status: http.StatusConflict, Code: "ORDER_CLOSED"}))

	httpx.Get(s, "/declared/{id}",
		func(_ context.Context, _ orderReq) (orderResp, error) {
			return orderResp{}, contract.NewError(contract.KindConflict, "ORDER_CLOSED", "closed")
		}, httpx.Public(), httpx.Errors(contract.ErrorSpec{Status: http.StatusConflict, Code: "ORDER_CLOSED"}))
}

type fakeTB struct {
	helperCalled bool
	fatalCalled  bool
	msg          string
}

func (f *fakeTB) Helper()                        { f.helperCalled = true }
func (f *fakeTB) Fatalf(format string, _ ...any) { f.fatalCalled = true; f.msg = format }
func (f *fakeTB) Errorf(string, ...any)          {}

type headerVerifier struct {
	header, value, subject string
}

func (v headerVerifier) Verify(_ context.Context, r *http.Request) (contract.Principal, error) {
	if got := r.Header.Get(v.header); got != v.value {
		return contract.Principal{}, contract.NewError(contract.KindUnauthenticated, "", "bad cred")
	}
	return contract.Principal{Subject: v.subject}, nil
}

func TestTestAppInMemoryRoundTrip(t *testing.T) {
	t.Parallel()
	ta := NewApp(t, registerOrderRoutes)

	res := ta.Get("/orders/o-123").Do()
	res.AssertStatus(http.StatusOK).AssertJSONPath("id", "o-123")

	var got orderResp
	res.Decode(&got)
	if got.ID != "o-123" || got.Note != "n" {
		t.Fatalf("Decode: got %+v", got)
	}
}

func TestTestAppIdentityAndPermGate(t *testing.T) {
	t.Parallel()
	ta := NewApp(t, registerOrderRoutes)

	ta.Get("/auth/ping").AsUser("u-1", "orders:write").
		Do().AssertStatus(http.StatusOK).AssertJSONPath("subject", "u-1")

	ta.Get("/auth/ping").Anonymous().
		Do().AssertStatus(http.StatusUnauthorized).AssertErrorCode("UNAUTHENTICATED")

	ta.Post("/orders").AsUser("u-2", "orders:write").
		JSON(createReq{Note: "中文备注"}).
		Do().AssertStatus(http.StatusOK).AssertJSONPath("note", "中文备注")

	ta.Post("/orders").AsUser("u-3").JSON(createReq{}).
		Do().AssertStatus(http.StatusForbidden).AssertErrorCode("FORBIDDEN")
}

func TestRequestBuilderTenantRolesContext(t *testing.T) {
	t.Parallel()
	ta := NewApp(t, registerOrderRoutes)

	ctx := context.WithValue(context.Background(), ctxTestKey{}, "trace-xyz")
	var got whoamiResp
	ta.Get("/auth/ping").
		AsUser("alice", "orders:read").
		AsTenant("tenant-42").
		AsRoles("admin", "auditor").
		WithContext(ctx).
		Do().
		AssertStatus(http.StatusOK).
		Decode(&got)

	if got.Subject != "alice" || got.Tenant != "tenant-42" || got.CtxVal != "trace-xyz" {
		t.Fatalf("unexpected identity: %+v", got)
	}
	if len(got.Roles) != 2 || got.Roles[0] != "admin" || got.Roles[1] != "auditor" {
		t.Fatalf("unexpected roles: %+v", got.Roles)
	}
}

func TestTestkitWithNamedAuthSchemes(t *testing.T) {
	t.Parallel()
	bearer := contract.AuthScheme{Name: "bearer", Type: "http", Scheme: "bearer"}
	apiKey := contract.AuthScheme{Name: "apiKey", Type: "apiKey", In: "header", HeaderName: "X-API-Key"}

	ta := NewAppWithOptions(t, func(s *httpx.Server) {
		httpx.Get(s, "/bearer", func(ctx context.Context, _ httpx.Empty) (whoamiResp, error) {
			p, _ := contract.PrincipalFromContext(ctx)
			return whoamiResp{Subject: p.Subject}, nil
		}, httpx.RequireAuth(), httpx.UseAuthScheme("bearer"))

		httpx.Get(s, "/apikey", func(ctx context.Context, _ httpx.Empty) (whoamiResp, error) {
			p, _ := contract.PrincipalFromContext(ctx)
			return whoamiResp{Subject: p.Subject}, nil
		}, httpx.RequireAuth(), httpx.UseAuthScheme("apiKey"))
	},
		httpx.WithAuthScheme(bearer, headerVerifier{"Authorization", "Bearer tok", "bearer-user"}),
		httpx.WithAuthScheme(apiKey, headerVerifier{"X-API-Key", "k-1", "key-user"}),
	)

	ta.Get("/bearer").Header("Authorization", "Bearer tok").
		Do().AssertStatus(http.StatusOK).AssertJSONPath("subject", "bearer-user")
	ta.Get("/bearer").Header("X-API-Key", "k-1").
		Do().AssertStatus(http.StatusUnauthorized).AssertErrorCode("UNAUTHENTICATED")

	ta.Get("/apikey").Header("X-API-Key", "k-1").
		Do().AssertStatus(http.StatusOK).AssertJSONPath("subject", "key-user")
	ta.Get("/apikey").Header("Authorization", "Bearer tok").
		Do().AssertStatus(http.StatusUnauthorized).AssertErrorCode("UNAUTHENTICATED")

	// Explicit WithAuthVerifier must not be overwritten by default TestAuthVerifier.
	customTA := NewAppWithOptions(t, func(s *httpx.Server) {
		httpx.Get(s, "/custom", func(ctx context.Context, _ httpx.Empty) (whoamiResp, error) {
			p, _ := contract.PrincipalFromContext(ctx)
			return whoamiResp{Subject: p.Subject}, nil
		}, httpx.RequireAuth())
	}, httpx.WithAuthVerifier(headerVerifier{"X-Custom-Auth", "secret", "custom-user"}))

	customTA.Get("/custom").AsUser("spoofed").
		Do().AssertStatus(http.StatusUnauthorized)
	customTA.Get("/custom").Header("X-Custom-Auth", "secret").
		Do().AssertStatus(http.StatusOK).AssertJSONPath("subject", "custom-user")
}

func TestDecodeExplicitEnvelopeMode(t *testing.T) {
	t.Parallel()
	const bigID int64 = 9007199254740993 // 2^53 + 1

	type bareDoc struct {
		Data string `json:"data"`
		ID   int64  `json:"id"`
	}
	type envPayload struct {
		ID   int64  `json:"id"`
		Note string `json:"note"`
	}

	ta := NewApp(t, func(s *httpx.Server) {
		httpx.Get(s, "/bare", func(_ context.Context, _ httpx.Empty) (bareDoc, error) {
			return bareDoc{Data: "not-an-envelope", ID: bigID}, nil
		}, httpx.Public())
		httpx.Get(s, "/env", func(_ context.Context, _ httpx.Empty) (map[string]any, error) {
			return map[string]any{"code": 200, "data": envPayload{ID: bigID, Note: "ok"}}, nil
		}, httpx.Public())
	})

	// Bare Decode must NOT blindly strip "data" and must preserve int64 > 2^53.
	var bare bareDoc
	bareRes := ta.Get("/bare").Do().AssertStatus(http.StatusOK).Decode(&bare)
	if bare.Data != "not-an-envelope" || bare.ID != bigID {
		t.Fatalf("bare Decode mismatch: got %+v, want data=not-an-envelope id=%d", bare, bigID)
	}
	var generic map[string]any
	bareRes.Decode(&generic)
	num, ok := generic["id"].(json.Number)
	if !ok || num.String() != "9007199254740993" {
		t.Fatalf("bare generic Decode lost precision: got %T %v", generic["id"], generic["id"])
	}

	// AssertJSONPath must also preserve int64 > 2^53 precision.
	bareRes.AssertJSONPath("id", bigID)

	// Explicit DecodeEnvelope unwraps the named field and preserves int64 > 2^53.
	var env envPayload
	envRes := ta.Get("/env").Do().AssertStatus(http.StatusOK).DecodeEnvelope("data", &env)
	if env.ID != bigID || env.Note != "ok" {
		t.Fatalf("DecodeEnvelope mismatch: got %+v, want id=%d", env, bigID)
	}

	probe := &fakeTB{}
	envRes.a = probe
	envRes.DecodeEnvelope("missing", &env)
	if !probe.fatalCalled || !probe.helperCalled {
		t.Fatalf("expected Fatal + Helper on missing envelope field, got %+v", probe)
	}

	// Trailing garbage and concatenated JSON values must fail cleanly.
	for _, raw := range []string{`{"id":1} junk`, `{"id":1}{"id":2}`} {
		p := &fakeTB{}
		ra := &ResponseAssertion{a: p, body: []byte(raw)}
		var out map[string]any
		ra.Decode(&out)
		if !p.fatalCalled {
			t.Errorf("Decode(%q) should fail on trailing data", raw)
		}
	}
}

func TestLookupPathOverflowAndEmptySegment(t *testing.T) {
	t.Parallel()
	doc := map[string]any{
		"items": []any{
			map[string]any{"id": "a"},
			map[string]any{"id": "b"},
		},
	}

	if got, ok := lookupPath(doc, "items.0.id"); !ok || got != "a" {
		t.Fatalf("items.0.id: got %v, %v", got, ok)
	}
	for _, bad := range []string{
		"",
		"items.",
		".items",
		"items..0",
		"items.-1",
		"items.+0",
		"items.2",
		"items.99999999999999999999999",
		"items.18446744073709551615",
		"items.abc",
	} {
		if got, ok := lookupPath(doc, bad); ok {
			t.Errorf("lookupPath(%q) = %v, true; want false", bad, got)
		}
	}
}

func TestFrameworkErrorNoDrift(t *testing.T) {
	t.Parallel()
	ta := NewApp(t, registerOrderRoutes)

	// Undeclared business error must fail drift check.
	driftRes := ta.Get("/drift/x").Do().AssertStatus(http.StatusConflict)
	probe := &fakeTB{}
	driftRes.a = probe
	driftRes.AssertErrorCode("UNDECLARED_X")
	if !probe.fatalCalled || !probe.helperCalled {
		t.Fatalf("expected contract-drift Fatal + Helper, got %+v", probe)
	}

	// Declared business error must pass.
	declRes := ta.Get("/declared/y").Do().AssertStatus(http.StatusConflict)
	probe2 := &fakeTB{}
	declRes.a = probe2
	declRes.AssertErrorCode("ORDER_CLOSED")
	if probe2.fatalCalled {
		t.Fatalf("declared code should pass, got Fatal: %s", probe2.msg)
	}

	// Framework-level errors must NOT trigger drift against endpoint ErrorSpecs.
	for _, code := range []string{
		"UNAUTHENTICATED",
		"FORBIDDEN",
		"VALIDATION_FAILED",
		"INVALID_JSON",
		"PAYLOAD_TOO_LARGE",
		"UNSUPPORTED_MEDIA_TYPE",
		"METHOD_NOT_ALLOWED",
		"NOT_FOUND",
		"RATE_LIMITED",
		"INTERNAL_ERROR",
		"SERVICE_UNAVAILABLE",
		"SERVICE_MISCONFIGURED",
		"GATEWAY_TIMEOUT",
		"REQUEST_CANCELED",
	} {
		body, _ := json.Marshal(map[string]any{"error": map[string]any{"code": code}})
		p := &fakeTB{}
		ra := &ResponseAssertion{
			a:        p,
			endpoint: driftRes.endpoint,
			method:   http.MethodGet,
			path:     "/drift/x",
			status:   http.StatusBadRequest,
			body:     body,
		}
		ra.AssertErrorCode(code)
		if p.fatalCalled {
			t.Errorf("framework error %q triggered false drift: %s", code, p.msg)
		}
	}
}

// Minimal stub driver for testing WithRollbackTx with zero external deps and no init().
type stubConnector struct {
	begins    atomic.Int64
	rollbacks atomic.Int64
	commits   atomic.Int64
}

func (c *stubConnector) Connect(context.Context) (driver.Conn, error) { return &stubConn{c: c}, nil }
func (c *stubConnector) Driver() driver.Driver                        { return stubDriver{} }

type stubDriver struct{}

func (stubDriver) Open(string) (driver.Conn, error) { return nil, errors.New("unused") }

type stubConn struct{ c *stubConnector }

func (*stubConn) Prepare(string) (driver.Stmt, error) { return nil, errors.New("unused") }
func (*stubConn) Close() error                        { return nil }
func (s *stubConn) Begin() (driver.Tx, error)         { s.c.begins.Add(1); return &stubTx{c: s.c}, nil }

type stubTx struct{ c *stubConnector }

func (t *stubTx) Commit() error   { t.c.commits.Add(1); return nil }
func (t *stubTx) Rollback() error { t.c.rollbacks.Add(1); return nil }

func TestWithRollbackTx(t *testing.T) {
	t.Parallel()
	conn := &stubConnector{}
	db := sql.OpenDB(conn)
	defer func() { _ = db.Close() }()

	t.Run("rolls back on cleanup", func(t *testing.T) {
		tx := WithRollbackTx(t, db)
		if tx == nil {
			t.Fatal("expected non-nil tx")
		}
		if conn.begins.Load() != 1 || conn.rollbacks.Load() != 0 {
			t.Fatalf("before cleanup: begins=%d rollbacks=%d", conn.begins.Load(), conn.rollbacks.Load())
		}
	})
	if conn.rollbacks.Load() != 1 || conn.commits.Load() != 0 {
		t.Fatalf("after cleanup: rollbacks=%d commits=%d", conn.rollbacks.Load(), conn.commits.Load())
	}

	t.Run("tolerates already committed tx", func(t *testing.T) {
		tx := WithRollbackTx(t, db)
		if err := tx.Commit(); err != nil {
			t.Fatalf("Commit: %v", err)
		}
	})
	if conn.commits.Load() != 1 {
		t.Fatalf("expected 1 commit, got %d", conn.commits.Load())
	}
}

func TestAssertionUsesDispatchedEndpoint(t *testing.T) {
	t.Parallel()
	app := NewApp(t, func(s *httpx.Server) {
		register := func(method, pattern string, status int) {
			s.Raw(method, pattern, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
			}), httpx.Public(), httpx.SuccessStatus(status))
		}
		register("GET", "/orders/{id}", 200)
		register("GET", "/orders/latest", 202)
		register("HEAD", "/orders/latest", 204)
		register("POST", "/only-post", 201)
		register("GET", "/files/{p...}", 200)
		register("GET", "/orders/{$}", 200)
	})
	for _, tc := range []struct {
		method, path string
		status       int
		want         string
	}{
		{"GET", "/orders/latest?full=1", 202, "GET /orders/latest"},
		{"HEAD", "/orders/latest", 204, "HEAD /orders/latest"},
		{"HEAD", "/orders/o-1", 200, "GET /orders/{id}"},
		{"GET", "/orders/new", 200, "GET /orders/{id}"},
		{"GET", "/only-post", 405, ""},
		{"POST", "/only-post", 201, "POST /only-post"},
		{"GET", "/orders/o-1/sub", 404, ""},
		{"GET", "/orders/", 200, "GET /orders/{$}"},
		{"GET", "/files/a/b/c", 200, "GET /files/{p...}"},
		{"GET", "/", 404, ""},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			res := app.req(tc.method, tc.path).Do()
			got := ""
			if m := res.endpoint; m != nil {
				got = m.Method + " " + m.Pattern
			}
			if res.Status() != tc.status || got != tc.want {
				t.Fatalf("got %d %q, want %d %q", res.Status(), got, tc.status, tc.want)
			}
		})
	}
}

func TestTestAppParallelRequests(t *testing.T) {
	t.Parallel()
	ta := NewApp(t, registerOrderRoutes)

	var wg sync.WaitGroup
	for _, id := range []string{"a", "b", "c", "d", "e", "f", "g", "h"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			ta.Get("/orders/"+id).Do().AssertStatus(http.StatusOK).AssertJSONPath("id", id)
		}(id)
	}
	wg.Wait()
}

func TestTestAppNotFoundAnd405(t *testing.T) {
	t.Parallel()
	ta := NewApp(t, registerOrderRoutes)

	ta.Get("/nope").Do().AssertStatus(http.StatusNotFound).AssertErrorCode("NOT_FOUND")
	ta.Delete("/auth/ping").Do().AssertStatus(http.StatusMethodNotAllowed).AssertErrorCode("METHOD_NOT_ALLOWED")
}

func TestTestAppPatchAndHeaderAssertions(t *testing.T) {
	t.Parallel()
	ta := NewApp(t, func(s *httpx.Server) {
		httpx.Patch(s, "/items/{id}", func(context.Context, orderReq) (map[string]string, error) {
			return map[string]string{"ok": "yes"}, nil
		}, httpx.Public())
	})
	resp := ta.Patch("/items/42").Do().AssertStatus(http.StatusOK).
		AssertHeader("Content-Type", "application/json; charset=utf-8")
	if resp.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Fatalf("Header() Content-Type = %q", resp.Header().Get("Content-Type"))
	}
}

func TestTestAppOptionInvocationCount(t *testing.T) {
	t.Parallel()
	var defaultCalls int
	NewAppWithOptions(t, registerOrderRoutes, func(*httpx.Server) error {
		defaultCalls++
		return nil
	})
	if defaultCalls != 1 {
		t.Fatalf("default auth invoked options %d times, want 1", defaultCalls)
	}

	var verifierCalls int
	NewAppWithOptions(t, registerOrderRoutes,
		func(*httpx.Server) error { verifierCalls++; return nil },
		httpx.WithAuthVerifier(headerVerifier{"X-Auth", "ok", "user"}),
	)
	if verifierCalls != 1 {
		t.Fatalf("WithAuthVerifier invoked options %d times, want 1", verifierCalls)
	}

	var schemeCalls int
	bearer := contract.AuthScheme{Name: "bearer", Type: "http", Scheme: "bearer"}
	NewAppWithOptions(t, func(s *httpx.Server) {
		httpx.Get(s, "/s", func(_ context.Context, _ httpx.Empty) (orderResp, error) {
			return orderResp{ID: "1"}, nil
		}, httpx.RequireAuth(), httpx.UseAuthScheme("bearer"))
	},
		func(*httpx.Server) error { schemeCalls++; return nil },
		httpx.WithAuthScheme(bearer, headerVerifier{"Authorization", "Bearer tok", "u"}),
	)
	if schemeCalls > 2 {
		t.Fatalf("WithAuthScheme invoked options %d times, want <= 2", schemeCalls)
	}
}

func TestTestAppRejectsWhitespaceSubject(t *testing.T) {
	t.Parallel()
	ta := NewApp(t, registerOrderRoutes)
	for _, sub := range []string{"", " ", "\t  \n"} {
		ta.Get("/auth/ping").Header(TestSubjectHeader, sub).
			Do().AssertStatus(http.StatusUnauthorized).AssertErrorCode("UNAUTHENTICATED")
	}
}

func TestTestAppHeadOptionsAndTestContext(t *testing.T) {
	t.Parallel()
	ta := NewApp(t, func(s *httpx.Server) {
		s.Raw(http.MethodHead, "/probe", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Context().Done() == nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.WriteHeader(http.StatusNoContent)
		}), httpx.Public(), httpx.SuccessStatus(http.StatusNoContent))
		s.Raw(http.MethodOptions, "/probe", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Context().Done() == nil {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			w.Header().Set("Allow", "HEAD, OPTIONS")
			w.WriteHeader(http.StatusNoContent)
		}), httpx.Public(), httpx.SuccessStatus(http.StatusNoContent))
	})

	ta.Head("/probe").Do().AssertStatus(http.StatusNoContent)
	ta.Options("/probe").Do().AssertStatus(http.StatusNoContent).AssertHeader("Allow", "HEAD, OPTIONS")
}
