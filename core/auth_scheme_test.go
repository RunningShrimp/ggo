package core

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"testing"
)

type schemeVerifier struct {
	header string
	calls  int
}

func (v *schemeVerifier) Verify(_ context.Context, r *http.Request) (Principal, error) {
	v.calls++
	value := r.Header.Get(v.header)
	if value == "" {
		return Principal{}, Unauthenticatedf("missing credentials")
	}
	p := Principal{Subject: v.header}
	if value == "writer" {
		p.Perms = map[string]struct{}{"write": {}}
	}
	return p, nil
}

func TestNamedAuthDispatchAndOpenAPI(t *testing.T) {
	staff := &schemeVerifier{header: "X-Staff"}
	job := &schemeVerifier{header: "X-Job"}
	app, err := NewApp(WithLogger(testLogger()), WithModules(fnModule{"example", func(r *Router) {
		Get(r, "/staff", func(c *Context, _ *Empty) (*Empty, error) {
			if p, ok := c.Principal(); !ok || p.Subject != staff.header {
				t.Fatalf("unexpected principal: %+v", p)
			}
			return nil, nil
		}, RequireAuth(), UseAuthScheme("Staff"))
		Raw(r, http.MethodPost, "/job", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusAccepted)
		}), UseAuthScheme("Job"), RequirePerm("write"))
		Get(r, "/public", func(*Context, *Empty) (*Empty, error) { return nil, nil }, Public())
	}}), WithAuthScheme(securitySchemeKey("Job"), job), WithAuthScheme(securitySchemeKey("Staff"), staff))
	if err != nil {
		t.Fatal(err)
	}

	both := map[string]string{"X-Staff": "reader", "X-Job": "writer"}
	for _, tc := range []struct {
		method, path                 string
		headers                      map[string]string
		status, staffCalls, jobCalls int
	}{
		{"GET", "/staff", both, 204, 1, 0},
		{"POST", "/job", both, 202, 0, 1},
		{"GET", "/staff", map[string]string{"X-Job": "writer"}, 401, 1, 0},
		{"POST", "/job", map[string]string{"X-Staff": "writer"}, 401, 0, 1},
		{"POST", "/job", map[string]string{"X-Job": "reader"}, 403, 0, 1},
		{"GET", "/public", both, 204, 0, 0},
	} {
		staff.calls, job.calls = 0, 0
		res := doReq(t, app.Handler(), tc.method, tc.path, nil, tc.headers)
		if res.Code != tc.status || staff.calls != tc.staffCalls || job.calls != tc.jobCalls {
			t.Errorf("%s %s: got status %d, calls (%d,%d), want %d (%d,%d)", tc.method, tc.path,
				res.Code, staff.calls, job.calls, tc.status, tc.staffCalls, tc.jobCalls)
		}
	}

	res := fetchOpenAPI(t, app)
	if res.Code != http.StatusOK {
		t.Fatalf("openapi status %d: %s", res.Code, res.Body)
	}
	type security []map[string][]string
	var doc struct {
		Paths      map[string]map[string]struct{ Security security }
		Components struct {
			SecuritySchemes map[string]struct{ Name string }
		}
	}
	if err := json.Unmarshal(res.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if schemes := doc.Components.SecuritySchemes; len(schemes) != 2 || schemes["Staff"].Name != "X-Staff" || schemes["Job"].Name != "X-Job" {
		t.Errorf("wrong schemes: %+v", schemes)
	}
	for _, tc := range []struct {
		path, method string
		want         security
	}{
		{"/staff", "get", security{{"Staff": {}}}},
		{"/job", "post", security{{"Job": {"write"}}}},
		{"/public", "get", security{}},
	} {
		if got := doc.Paths[tc.path][tc.method].Security; !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s security = %#v, want %#v", tc.path, got, tc.want)
		}
	}
}

func TestNamedAuthRejectsInvalidConfig(t *testing.T) {
	v := &fakeVerifier{}
	scheme := securitySchemeKey("one")
	named := WithAuthScheme(scheme, v)
	legacy := WithAuthVerifier(v)
	docs := WithSecuritySchemes(securitySchemeKey("other"))
	route := func(opts ...EndpointOption) Option {
		return WithModules(fnModule{"example", func(r *Router) {
			Get(r, "/private", func(*Context, *Empty) (*Empty, error) { return nil, nil }, opts...)
		}})
	}
	use := UseAuthScheme("one")
	for _, tc := range []struct {
		name, want string
		opts       []Option
	}{
		{"legacy nil pointer", "non-nil", []Option{WithAuthVerifier((*fakeVerifier)(nil))}},
		{"legacy conflicting policies", "conflicting", []Option{legacy, route(RequirePerm("write"), Public())}},
		{"nil verifier", "non-nil", []Option{WithAuthScheme(scheme, nil)}},
		{"nil pointer", "non-nil", []Option{WithAuthScheme(scheme, (*fakeVerifier)(nil))}},
		{"invalid scheme", "security scheme", []Option{WithAuthScheme(SecurityScheme{Name: "one"}, v)}},
		{"bad name", "name", []Option{WithAuthScheme(securitySchemeKey("two words"), v)}},
		{"missing flows", "apiKey or http", []Option{WithAuthScheme(SecurityScheme{Name: "oauth", Type: "oauth2"}, v)}},
		{"missing discovery", "apiKey or http", []Option{WithAuthScheme(SecurityScheme{Name: "oidc", Type: "openIdConnect"}, v)}},
		{"conflicting policies", "conflicting", []Option{named, route(Public(), RequireAuth(), use)}},
		{"permission downgrade", "conflicting", []Option{named, route(RequirePerm("write"), RequireAuth(), use)}},
		{"duplicate", "duplicate", []Option{named, named}},
		{"legacy first", "cannot mix", []Option{legacy, named}},
		{"legacy last", "cannot mix", []Option{named, legacy}},
		{"docs first", "cannot mix", []Option{docs, named}},
		{"docs last", "cannot mix", []Option{named, docs}},
		{"no selector", "UseAuthScheme", []Option{named, route(RequireAuth())}},
		{"legacy selector", "unknown", []Option{legacy, route(use, RequireAuth())}},
		{"wrong name", "unknown", []Option{named, route(RequirePerm("read"), UseAuthScheme("typo"))}},
		{"empty", "name", []Option{named, route(UseAuthScheme(""), RequireAuth())}},
		{"repeated", "multiple", []Option{named, route(use, RequireAuth(), use)}},
		{"public", "RequireAuth", []Option{named, route(use, Public())}},
		{"unset", "RequireAuth", []Option{named, WithStrictAuth(false), route(use)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, err := NewApp(append([]Option{WithLogger(testLogger())}, tc.opts...)...)
			if app != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want failure containing %q, got %v", tc.want, err)
			}
		})
	}
}

// 与 BenchmarkMiddlewareChain 使用相同负载，只改变校验器装配方式。
func BenchmarkNamedAuthMiddlewareChain(b *testing.B) {
	app, err := NewApp(WithLogger(slog.New(slog.NewJSONHandler(io.Discard, nil))),
		WithAuthScheme(securitySchemeKey("one"), benchVerifier{}),
		WithAuthScheme(securitySchemeKey("two"), benchVerifier{}),
		WithModules(fnModule{"bench", func(r *Router) {
			Post(r, "/orders/{id}/review", func(_ *Context, req *benchOrderReq) (*benchOrderResp, error) {
				return &benchOrderResp{ID: req.ID, Note: req.Note}, nil
			}, RequireAuth(), UseAuthScheme("two"))
		}}))
	if err != nil {
		b.Fatal(err)
	}
	benchServeBody(b, app.Handler(), "/orders/7/review?page=1", `{"note":"bench"}`)
}
