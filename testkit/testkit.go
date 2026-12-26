// Package testkit provides a zero-port in-memory HTTP test harness for gGo httpx servers.
package testkit

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
)

const (
	TestSubjectHeader = "X-GGo-Test-Subject"
	TestPermsHeader   = "X-GGo-Test-Perms"
	TestRolesHeader   = "X-GGo-Test-Roles"
	TestTenantHeader  = "X-GGo-Test-Tenant"
)

// TestAuthVerifier builds a contract.Principal from test headers without real keys/JWTs.
type TestAuthVerifier struct{}

func (TestAuthVerifier) Verify(_ context.Context, r *http.Request) (contract.Principal, error) {
	sub := r.Header.Get(TestSubjectHeader)
	if sub == "" {
		return contract.Principal{}, contract.NewError(contract.KindUnauthenticated, "", "missing "+TestSubjectHeader)
	}
	split := func(k string) []string {
		return strings.FieldsFunc(r.Header.Get(k), func(c rune) bool { return c == ',' || c == ' ' || c == '\t' })
	}
	perms := map[string]struct{}{}
	for _, v := range split(TestPermsHeader) {
		perms[v] = struct{}{}
	}
	return contract.Principal{Subject: sub, Tenant: r.Header.Get(TestTenantHeader), Roles: split(TestRolesHeader), Perms: perms}, nil
}

// TestApp wraps an in-memory httpx.Server with fluent requests and assertions.
type TestApp struct {
	t         testing.TB
	Server    *httpx.Server
	endpoints map[string]*httpx.EndpointMeta
}

// NewApp creates a TestApp with default TestAuthVerifier and test log output.
func NewApp(t testing.TB, register func(*httpx.Server)) *TestApp {
	t.Helper()
	return NewAppWithOptions(t, register)
}

// NewAppWithOptions creates a TestApp; TestAuthVerifier is injected only when opts
// do not explicitly configure WithAuthVerifier or WithAuthScheme.
func NewAppWithOptions(t testing.TB, register func(*httpx.Server), opts ...httpx.Option) *TestApp {
	t.Helper()
	ta := &TestApp{t: t, endpoints: map[string]*httpx.EndpointMeta{}}
	base := []httpx.Option{httpx.WithLogger(slog.New(slog.NewTextHandler(t.Output(), nil))), httpx.WithMiddleware(ta.captureEndpoint)}
	if hasAuth, err := hasExplicitAuth(opts); err != nil {
		t.Fatalf("testkit: NewApp: %v", err)
	} else if !hasAuth {
		base = append(base, httpx.WithAuthVerifier(TestAuthVerifier{}))
	}
	srv, err := httpx.New(append(base, opts...)...)
	if err != nil {
		t.Fatalf("testkit: NewApp: %v", err)
	}
	if register != nil {
		register(srv)
	}
	if err := srv.Build(); err != nil {
		t.Fatalf("testkit: Build: %v", err)
	}
	ta.Server = srv
	for _, e := range srv.Endpoints() {
		ta.endpoints[e.Method+" "+e.Pattern] = &e
	}
	return ta
}

func hasExplicitAuth(opts []httpx.Option) (bool, error) {
	probe := contract.AuthScheme{Name: "ggo-test-probe", Type: "http", Scheme: "bearer"}
	for _, check := range []httpx.Option{httpx.WithAuthVerifier(TestAuthVerifier{}), httpx.WithAuthScheme(probe, TestAuthVerifier{})} {
		s, err := httpx.New(opts...)
		if err != nil {
			return false, err
		}
		if check(s) != nil {
			return true, nil
		}
	}
	return false, nil
}

func (a *TestApp) Get(p string) *RequestBuilder    { return a.req(http.MethodGet, p) }
func (a *TestApp) Post(p string) *RequestBuilder   { return a.req(http.MethodPost, p) }
func (a *TestApp) Put(p string) *RequestBuilder    { return a.req(http.MethodPut, p) }
func (a *TestApp) Patch(p string) *RequestBuilder  { return a.req(http.MethodPatch, p) }
func (a *TestApp) Delete(p string) *RequestBuilder { return a.req(http.MethodDelete, p) }
func (a *TestApp) req(m, p string) *RequestBuilder {
	return &RequestBuilder{a: a, method: m, path: p, header: http.Header{}}
}

// RequestBuilder constructs a single in-memory HTTP request.
type RequestBuilder struct {
	a      *TestApp
	method string
	path   string
	ctx    context.Context
	header http.Header
	body   []byte
}

func (r *RequestBuilder) csv(k string, vals []string) *RequestBuilder {
	if len(vals) > 0 {
		r.header.Set(k, strings.Join(vals, ","))
	}
	return r
}
func (r *RequestBuilder) AsUser(id string, perms ...string) *RequestBuilder {
	return r.Header(TestSubjectHeader, id).csv(TestPermsHeader, perms)
}
func (r *RequestBuilder) AsRoles(roles ...string) *RequestBuilder {
	return r.csv(TestRolesHeader, roles)
}
func (r *RequestBuilder) AsTenant(tenant string) *RequestBuilder {
	return r.Header(TestTenantHeader, tenant)
}
func (r *RequestBuilder) WithContext(ctx context.Context) *RequestBuilder { r.ctx = ctx; return r }
func (r *RequestBuilder) Header(k, v string) *RequestBuilder              { r.header.Set(k, v); return r }
func (r *RequestBuilder) Raw(body []byte) *RequestBuilder                 { r.body = body; return r }
func (r *RequestBuilder) Anonymous() *RequestBuilder {
	for _, h := range []string{TestSubjectHeader, TestPermsHeader, TestRolesHeader, TestTenantHeader} {
		r.header.Del(h)
	}
	return r
}
func (r *RequestBuilder) JSON(body any) *RequestBuilder {
	r.a.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		r.a.t.Fatalf("testkit: JSON marshal: %v", err)
	}
	r.body = b
	r.header.Set("Content-Type", "application/json")
	return r
}

type assertionKey struct{}

func (a *TestApp) captureEndpoint(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if matched, ok := req.Context().Value(assertionKey{}).(*atomic.Pointer[httpx.EndpointMeta]); ok {
			defer func() {
				pat := httpx.RoutePattern(req.Context())
				m := a.endpoints[req.Method+" "+pat]
				if m == nil && req.Method == http.MethodHead {
					m = a.endpoints[http.MethodGet+" "+pat]
				}
				matched.Store(m)
			}()
		}
		next.ServeHTTP(w, req)
	})
}

func (r *RequestBuilder) Do() *ResponseAssertion {
	var matched atomic.Pointer[httpx.EndpointMeta]
	ctx := context.WithValue(cmp.Or(r.ctx, context.Background()), assertionKey{}, &matched)
	req := httptest.NewRequestWithContext(ctx, r.method, r.path, bytes.NewReader(r.body))
	req.Header = r.header.Clone()
	rec := httptest.NewRecorder()
	r.a.Server.ServeHTTP(rec, req)
	return &ResponseAssertion{a: r.a.t, method: r.method, path: r.path, endpoint: matched.Load(), status: rec.Code, body: rec.Body.Bytes(), header: rec.Header().Clone()}
}

// WithRollbackTx starts a SQL transaction rolled back during t.Cleanup.
func WithRollbackTx(t testing.TB, db *sql.DB) *sql.Tx {
	t.Helper()
	tx, err := db.BeginTx(context.WithoutCancel(context.Background()), nil)
	if err != nil {
		t.Fatalf("testkit: WithRollbackTx: %v", err)
	}
	t.Cleanup(func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Errorf("testkit: WithRollbackTx rollback: %v", err)
		}
	})
	return tx
}

// ResponseAssertion provides chainable assertions on a single test response.
type ResponseAssertion struct {
	a        testingTB
	endpoint *httpx.EndpointMeta
	method   string
	path     string
	status   int
	body     []byte
	header   http.Header
}

type testingTB interface {
	Helper()
	Fatalf(format string, args ...any)
}

func (r *ResponseAssertion) Status() int         { return r.status }
func (r *ResponseAssertion) Body() []byte        { return r.body }
func (r *ResponseAssertion) Header() http.Header { return r.header }

func (r *ResponseAssertion) AssertStatus(code int) *ResponseAssertion {
	r.a.Helper()
	if r.status != code {
		r.a.Fatalf("AssertStatus %s %s: got %d want %d, body: %.512s", r.method, r.path, r.status, code, r.body)
	}
	return r
}

func (r *ResponseAssertion) AssertHeader(key, want string) *ResponseAssertion {
	r.a.Helper()
	if got := r.header.Get(key); got != want {
		r.a.Fatalf("AssertHeader %q: got %q want %q", key, got, want)
	}
	return r
}

func (r *ResponseAssertion) jsonPath(op, path string) (any, bool) {
	r.a.Helper()
	var doc any
	if err := decodeJSON(r.body, &doc); err != nil {
		r.a.Fatalf("%s %q: %v; body: %.512s", op, path, err, r.body)
		return nil, false
	}
	got, ok := lookupPath(doc, path)
	if !ok {
		r.a.Fatalf("%s %q: path not found in %.512s", op, path, r.body)
	}
	return got, ok
}

func (r *ResponseAssertion) AssertErrorCode(code string) *ResponseAssertion {
	r.a.Helper()
	got, ok := r.jsonPath("AssertErrorCode", "error.code")
	if !ok {
		return r
	}
	if s, ok := got.(string); !ok || s == "" || s != code {
		r.a.Fatalf("AssertErrorCode %q on %s %s: got %#v body=%.512s", code, r.method, r.path, got, r.body)
		return r
	}
	if m := r.endpoint; m != nil && len(m.ErrorSpecs) > 0 && !isFrameworkError(code) &&
		!slices.ContainsFunc(m.ErrorSpecs, func(s contract.ErrorSpec) bool { return s.Code == code }) {
		r.a.Fatalf("AssertErrorCode contract drift: %s %s does not declare %q", m.Method, m.Pattern, code)
	}
	return r
}

func (r *ResponseAssertion) AssertJSONPath(path string, want any) *ResponseAssertion {
	r.a.Helper()
	got, ok := r.jsonPath("AssertJSONPath", path)
	if !ok {
		return r
	}
	var normWant any
	if wb, err := json.Marshal(want); err != nil || decodeJSON(wb, &normWant) != nil {
		r.a.Fatalf("AssertJSONPath %q: want not JSON-comparable: %#v", path, want)
	} else if !reflect.DeepEqual(got, normWant) {
		r.a.Fatalf("AssertJSONPath %q: got %#v want %#v", path, got, normWant)
	}
	return r
}

// Decode decodes bare JSON directly into target without stripping any field.
func (r *ResponseAssertion) Decode(target any) *ResponseAssertion {
	r.a.Helper()
	if err := decodeJSON(r.body, target); err != nil {
		r.a.Fatalf("Decode: %v; body: %.512s", err, r.body)
	}
	return r
}

// DecodeEnvelope unwraps the named top-level JSON field and decodes it into target.
func (r *ResponseAssertion) DecodeEnvelope(field string, target any) *ResponseAssertion {
	r.a.Helper()
	var env map[string]json.RawMessage
	if err := json.Unmarshal(r.body, &env); err != nil {
		r.a.Fatalf("DecodeEnvelope %q: %v; body: %.512s", field, err, r.body)
		return r
	}
	if raw, ok := env[field]; !ok {
		r.a.Fatalf("DecodeEnvelope %q: missing field in %.512s", field, r.body)
	} else if err := decodeJSON(raw, target); err != nil {
		r.a.Fatalf("DecodeEnvelope %q: %v; payload: %.512s", field, err, raw)
	}
	return r
}

func lookupPath(doc any, path string) (any, bool) {
	cur := doc
	for seg := range strings.SplitSeq(path, ".") {
		if seg == "" {
			return nil, false
		}
		if m, ok := cur.(map[string]any); ok {
			if cur, ok = m[seg]; !ok {
				return nil, false
			}
			continue
		}
		arr, ok := cur.([]any)
		idx, err := strconv.ParseUint(seg, 10, 64)
		if !ok || err != nil || idx >= uint64(len(arr)) {
			return nil, false
		}
		cur = arr[idx]
	}
	return cur, true
}

func decodeJSON(b []byte, target any) error {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(target); err != nil {
		return err
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("trailing JSON data")
		}
		return err
	}
	return nil
}

func isFrameworkError(code string) bool {
	return slices.Contains([]string{"UNAUTHENTICATED", "FORBIDDEN", "VALIDATION_FAILED", "METHOD_NOT_ALLOWED", "NOT_FOUND", "RATE_LIMITED"}, code)
}
