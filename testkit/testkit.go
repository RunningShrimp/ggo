// Package testkit provides a zero-port in-memory HTTP test harness for gGo httpx servers.
package testkit

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
	// TestSubjectHeader supplies the authenticated subject for TestAuthVerifier.
	TestSubjectHeader = "X-GGo-Test-Subject"
	// TestPermsHeader supplies comma- or whitespace-separated permissions.
	TestPermsHeader = "X-GGo-Test-Perms"
	// TestRolesHeader supplies comma- or whitespace-separated roles.
	TestRolesHeader = "X-GGo-Test-Roles"
	// TestTenantHeader supplies the authenticated tenant identifier.
	TestTenantHeader = "X-GGo-Test-Tenant"
)

// TestAuthVerifier builds a contract.Principal from test headers without real keys/JWTs.
type TestAuthVerifier struct{}

// Verify extracts a contract.Principal from test headers and rejects missing or
// whitespace-only subjects.
func (TestAuthVerifier) Verify(_ context.Context, r *http.Request) (contract.Principal, error) {
	sub := strings.TrimSpace(r.Header.Get(TestSubjectHeader))
	if sub == "" {
		return contract.Principal{}, contract.NewError(
			contract.KindUnauthenticated, "", "missing "+TestSubjectHeader,
		)
	}
	split := func(k string) []string {
		return strings.FieldsFunc(r.Header.Get(k), func(c rune) bool {
			return c == ',' || c == ' ' || c == '\t'
		})
	}
	perms := map[string]struct{}{}
	for _, v := range split(TestPermsHeader) {
		perms[v] = struct{}{}
	}
	return contract.Principal{
		Subject: sub,
		Tenant:  r.Header.Get(TestTenantHeader),
		Roles:   split(TestRolesHeader),
		Perms:   perms,
	}, nil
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
	base := []httpx.Option{
		httpx.WithAuthVerifier(TestAuthVerifier{}),
		httpx.WithLogger(slog.New(slog.NewTextHandler(t.Output(), nil))),
		httpx.WithMiddleware(ta.captureEndpoint),
	}
	// Apply TestAuthVerifier upfront so opts run once for default and WithAuthVerifier
	// callers; retry without it only if opts explicitly register WithAuthScheme.
	srv, err := httpx.New(append(base, opts...)...)
	if err != nil && strings.Contains(err.Error(), "WithAuthScheme conflicts with WithAuthVerifier") {
		srv, err = httpx.New(append(base[1:], opts...)...)
	}
	require(t, err == nil, "testkit: NewApp: %v", err)
	if register != nil {
		register(srv)
	}
	err = srv.Build()
	require(t, err == nil, "testkit: Build: %v", err)
	ta.Server = srv
	for _, e := range srv.Endpoints() {
		ta.endpoints[e.Method+" "+e.Pattern] = &e
	}
	return ta
}

// Get creates a GET RequestBuilder for path p.
func (a *TestApp) Get(p string) *RequestBuilder { return a.req(http.MethodGet, p) }

// Head creates a HEAD RequestBuilder for path p.
func (a *TestApp) Head(p string) *RequestBuilder { return a.req(http.MethodHead, p) }

// Options creates an OPTIONS RequestBuilder for path p.
func (a *TestApp) Options(p string) *RequestBuilder { return a.req(http.MethodOptions, p) }

// Post creates a POST RequestBuilder for path p.
func (a *TestApp) Post(p string) *RequestBuilder { return a.req(http.MethodPost, p) }

// Put creates a PUT RequestBuilder for path p.
func (a *TestApp) Put(p string) *RequestBuilder { return a.req(http.MethodPut, p) }

// Patch creates a PATCH RequestBuilder for path p.
func (a *TestApp) Patch(p string) *RequestBuilder { return a.req(http.MethodPatch, p) }

// Delete creates a DELETE RequestBuilder for path p.
func (a *TestApp) Delete(p string) *RequestBuilder { return a.req(http.MethodDelete, p) }

func (a *TestApp) req(m, p string) *RequestBuilder {
	return &RequestBuilder{a: a, method: m, path: p, header: http.Header{}}
}

// RequestBuilder constructs a single in-memory HTTP request.
type RequestBuilder struct {
	a            *TestApp
	method, path string
	ctx          context.Context
	header       http.Header
	body         []byte
}

func (r *RequestBuilder) csv(k string, vals []string) *RequestBuilder {
	if len(vals) > 0 {
		r.header.Set(k, strings.Join(vals, ","))
	}
	return r
}

// AsUser sets the test subject header and optional permission headers.
func (r *RequestBuilder) AsUser(id string, perms ...string) *RequestBuilder {
	return r.Header(TestSubjectHeader, id).csv(TestPermsHeader, perms)
}

// AsRoles sets the test roles header.
func (r *RequestBuilder) AsRoles(roles ...string) *RequestBuilder {
	return r.csv(TestRolesHeader, roles)
}

// AsTenant sets the test tenant header.
func (r *RequestBuilder) AsTenant(tenant string) *RequestBuilder {
	return r.Header(TestTenantHeader, tenant)
}

// WithContext overrides the request context passed to ServeHTTP.
func (r *RequestBuilder) WithContext(ctx context.Context) *RequestBuilder {
	r.ctx = ctx
	return r
}

// Header sets header key k to v.
func (r *RequestBuilder) Header(k, v string) *RequestBuilder {
	r.header.Set(k, v)
	return r
}

// Raw sets the raw request body bytes.
func (r *RequestBuilder) Raw(body []byte) *RequestBuilder {
	r.body = body
	return r
}

// Anonymous clears all test identity headers from the request.
func (r *RequestBuilder) Anonymous() *RequestBuilder {
	for _, h := range []string{TestSubjectHeader, TestPermsHeader, TestRolesHeader, TestTenantHeader} {
		r.header.Del(h)
	}
	return r
}

// JSON marshals body as JSON and sets Content-Type to application/json.
func (r *RequestBuilder) JSON(body any) *RequestBuilder {
	r.a.t.Helper()
	b, err := json.Marshal(body)
	require(r.a.t, err == nil, "testkit: JSON marshal: %v", err)
	return r.Raw(b).Header("Content-Type", "application/json")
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

// Do executes the constructed request in memory and returns a ResponseAssertion.
func (r *RequestBuilder) Do() *ResponseAssertion {
	var matched atomic.Pointer[httpx.EndpointMeta]
	ctx := context.WithValue(cmp.Or(r.ctx, r.a.t.Context()), assertionKey{}, &matched)
	req := httptest.NewRequestWithContext(ctx, r.method, r.path, bytes.NewReader(r.body))
	req.Header = r.header.Clone()
	rec := httptest.NewRecorder()
	r.a.Server.ServeHTTP(rec, req)
	return &ResponseAssertion{
		a:        r.a.t,
		method:   r.method,
		path:     r.path,
		endpoint: matched.Load(),
		status:   rec.Code,
		body:     rec.Body.Bytes(),
		header:   rec.Header().Clone(),
	}
}

// WithRollbackTx starts a SQL transaction rolled back during t.Cleanup.
// It strips cancellation from t.Context() so rollback runs deterministically
// in t.Cleanup instead of racing database/sql's background awaitDone handler.
func WithRollbackTx(t testing.TB, db *sql.DB) *sql.Tx {
	t.Helper()
	tx, err := db.BeginTx(context.WithoutCancel(t.Context()), nil)
	require(t, err == nil, "testkit: WithRollbackTx: %v", err)
	t.Cleanup(func() {
		if err := tx.Rollback(); err != nil && !errors.Is(err, sql.ErrTxDone) {
			t.Errorf("testkit: WithRollbackTx rollback: %v", err)
		}
	})
	return tx
}

// ResponseAssertion provides chainable assertions on a single test response.
type ResponseAssertion struct {
	a            testingTB
	endpoint     *httpx.EndpointMeta
	method, path string
	status       int
	body         []byte
	header       http.Header
}

type testingTB interface {
	Helper()
	Fatalf(format string, args ...any)
}

// Status returns the HTTP status code.
func (r *ResponseAssertion) Status() int { return r.status }

// Body returns the raw response body bytes.
func (r *ResponseAssertion) Body() []byte { return r.body }

// Header returns a copy of the response headers.
func (r *ResponseAssertion) Header() http.Header { return r.header }

// AssertStatus fails the test if the response status does not equal code.
func (r *ResponseAssertion) AssertStatus(code int) *ResponseAssertion {
	r.a.Helper()
	require(r.a, r.status == code,
		"AssertStatus %s %s: got %d want %d, body: %.512s", r.method, r.path, r.status, code, r.body)
	return r
}

// AssertHeader fails the test if response header key does not equal want.
func (r *ResponseAssertion) AssertHeader(key, want string) *ResponseAssertion {
	r.a.Helper()
	got := r.header.Get(key)
	require(r.a, got == want, "AssertHeader %q: got %q want %q", key, got, want)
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
	require(r.a, ok, "%s %q: path not found in %.512s", op, path, r.body)
	return got, ok
}

// AssertErrorCode verifies error.code matches code and flags contract drift
// when a non-framework error is absent from the endpoint's declared ErrorSpecs.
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

// AssertJSONPath verifies the JSON value at dot-separated path equals want.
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
	err := decodeJSON(r.body, target)
	require(r.a, err == nil, "Decode: %v; body: %.512s", err, r.body)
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
	if !json.Valid(b) {
		return errors.New("invalid or trailing JSON data")
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	return dec.Decode(target)
}

func isFrameworkError(code string) bool {
	switch code {
	case "UNAUTHENTICATED",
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
		"REQUEST_CANCELED":
		return true
	default:
		return false
	}
}
