package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- 测试辅助 ----

func testLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(&bytes.Buffer{}, nil))
}

// testApp 构建最小可用 App。
func testApp(t *testing.T, opts ...Option) (*App, *Router) {
	t.Helper()
	all := append([]Option{WithLogger(testLogger())}, opts...)
	a, err := NewApp(all...)
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	return a, a.newRouter()
}

func doReq(t *testing.T, h http.Handler, method, target string, body []byte, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	var rdr *bytes.Reader
	if body == nil {
		rdr = bytes.NewReader(nil)
	} else {
		rdr = bytes.NewReader(body)
	}
	req := httptest.NewRequest(method, target, rdr)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func errBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("response is not JSON: %v; body=%q", err, rec.Body.String())
	}
	e, ok := m["error"].(map[string]any)
	if !ok {
		t.Fatalf("missing error envelope: %s", rec.Body.String())
	}
	return e
}

// ---- 请求/响应类型 ----

type getUserReq struct {
	ID  int64  `bind:"path:id" validate:"required,gt=0"`
	Ver string `bind:"query:ver"`
}

type getUserResp struct {
	ID   int64  `json:"id"`
	Ver  string `json:"ver"`
	Host string `json:"host"`
}

type createOrderReq struct {
	SKU string `json:"sku" validate:"required,min=3"`
	Qty int    `json:"qty" validate:"required,min=1"`
}

type createOrderResp struct {
	ID string `json:"id"`
}

type echoBodyReq struct {
	Lo int `json:"lo"`
	Hi int `json:"hi"`
}

func (r *echoBodyReq) Validate() error {
	if r.Hi < r.Lo {
		return Invalidf("hi must be >= lo").WithViolations(
			FieldViolation{Field: "hi", Rule: "gte_field", Message: "hi must be >= lo"})
	}
	return nil
}

// ---- 流水线端到端 ----

func TestPipelineGetPathAndQuery(t *testing.T) {
	a, r := testApp(t)
	Get(r, "/users/{id}", func(c *Context, req *getUserReq) (*getUserResp, error) {
		p, hasP := c.Principal()
		if hasP {
			t.Errorf("unexpected principal on public endpoint: %v", p)
		}
		if c.RequestID() == "" {
			t.Error("request id must be injected by middleware")
		}
		return &getUserResp{ID: req.ID, Ver: req.Ver}, nil
	}, Public(), Summary("get user"))
	h := a.Handler()

	rec := doReq(t, h, http.MethodGet, "/users/42?ver=v2", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var got getUserResp
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v body=%s", err, rec.Body.String())
	}
	if got.ID != 42 || got.Ver != "v2" {
		t.Fatalf("bad echo: %+v", got)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content-type = %q", ct)
	}
}

func TestPipelinePathParseViolation(t *testing.T) {
	a, r := testApp(t)
	Get(r, "/users/{id}", func(c *Context, req *getUserReq) (*getUserResp, error) {
		return &getUserResp{ID: req.ID}, nil
	}, Public())
	rec := doReq(t, a.Handler(), http.MethodGet, "/users/abc", nil, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	e := errBody(t, rec)
	fields, _ := e["fields"].([]any)
	if len(fields) == 0 {
		t.Fatalf("expected field violations: %s", rec.Body.String())
	}
	f := fields[0].(map[string]any)
	if f["field"] != "id" || f["rule"] != "parse" {
		t.Fatalf("bad violation: %v", f)
	}
}

func TestPipelineValidateRuleViolation(t *testing.T) {
	a, r := testApp(t)
	Get(r, "/items/{id}", func(c *Context, req *getUserReq) (*getUserResp, error) {
		return &getUserResp{ID: req.ID}, nil
	}, Public())
	rec := doReq(t, a.Handler(), http.MethodGet, "/items/0", nil, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	e := errBody(t, rec)
	fields := e["fields"].([]any)
	f := fields[0].(map[string]any)
	// required 优先裁决零值（docs/design/01 §3.4：空值交给 required），rule 应为 required。
	if f["field"] != "id" || f["rule"] != "required" {
		t.Fatalf("bad violation: %v", f)
	}
}

func TestPipelinePostJSONBody(t *testing.T) {
	a, r := testApp(t)
	Post(r, "/orders", func(c *Context, req *createOrderReq) (*createOrderResp, error) {
		return &createOrderResp{ID: req.SKU + "-1"}, nil
	}, Public())
	h := a.Handler()

	rec := doReq(t, h, http.MethodPost, "/orders",
		[]byte(`{"sku":"ABC123","qty":3}`), map[string]string{"Content-Type": "application/json"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var got createOrderResp
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.ID != "ABC123-1" {
		t.Fatalf("bad id: %q", got.ID)
	}
}

func TestPipelineBodyValidationViolations(t *testing.T) {
	a, r := testApp(t)
	Post(r, "/orders", func(c *Context, req *createOrderReq) (*createOrderResp, error) {
		return &createOrderResp{}, nil
	}, Public())
	rec := doReq(t, a.Handler(), http.MethodPost, "/orders",
		[]byte(`{"sku":"AB","qty":0}`), nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	e := errBody(t, rec)
	fields := e["fields"].([]any)
	if len(fields) < 2 {
		t.Fatalf("want sku+qty violations, got %s", rec.Body.String())
	}
}

func TestPipelineUnknownJSONFieldRejected(t *testing.T) {
	a, r := testApp(t)
	Post(r, "/orders", func(c *Context, req *createOrderReq) (*createOrderResp, error) {
		return &createOrderResp{}, nil
	}, Public())
	rec := doReq(t, a.Handler(), http.MethodPost, "/orders",
		[]byte(`{"sku":"ABC","qty":1,"evil":true}`), nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown field must 400, got %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestPipelineCustomValidate(t *testing.T) {
	a, r := testApp(t)
	Post(r, "/range", func(c *Context, req *echoBodyReq) (*Empty, error) {
		return nil, nil
	}, Public())
	rec := doReq(t, a.Handler(), http.MethodPost, "/range",
		[]byte(`{"lo":10,"hi":5}`), nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	fields := errBody(t, rec)["fields"].([]any)
	f := fields[0].(map[string]any)
	if f["field"] != "hi" {
		t.Fatalf("bad field: %v", f)
	}
	// 合法区间应通过并返回 204（Resp=Empty）。
	rec = doReq(t, a.Handler(), http.MethodPost, "/range",
		[]byte(`{"lo":1,"hi":5}`), nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

// ---- 路由行为 ----

func TestRoutingNotFoundAndMethodNotAllowed(t *testing.T) {
	a, r := testApp(t)
	Get(r, "/users/{id}", func(c *Context, req *getUserReq) (*getUserResp, error) {
		return &getUserResp{ID: req.ID}, nil
	}, Public())
	Post(r, "/users/{id}", func(c *Context, req *createOrderReq) (*createOrderResp, error) {
		return &createOrderResp{}, nil
	}, Public())
	h := a.Handler()

	rec := doReq(t, h, http.MethodGet, "/definitely/missing", nil, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}
	if code := errBody(t, rec)["code"]; code != "NOT_FOUND" {
		t.Fatalf("code = %v", code)
	}

	rec = doReq(t, h, http.MethodDelete, "/users/5", nil, nil)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if allow := rec.Header().Get("Allow"); !strings.Contains(allow, "GET") || !strings.Contains(allow, "POST") {
		t.Fatalf("Allow = %q", allow)
	}
	if code := errBody(t, rec)["code"]; code != "METHOD_NOT_ALLOWED" {
		t.Fatalf("code = %v", code)
	}
}

func TestRoutingHEADFallbackToGET(t *testing.T) {
	a, r := testApp(t)
	Get(r, "/users/{id}", func(c *Context, req *getUserReq) (*getUserResp, error) {
		return &getUserResp{ID: req.ID}, nil
	}, Public())
	rec := doReq(t, a.Handler(), http.MethodHead, "/users/7", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("HEAD must not carry a body, got %q", rec.Body.String())
	}
}

func TestRoutingDuplicateRejected(t *testing.T) {
	_, err := NewApp(WithLogger(testLogger()), WithModules(fnModule{"dup", func(r *Router) {
		Get(r, "/dup", func(c *Context, req *Empty) (*Empty, error) { return nil, nil }, Public())
		Get(r, "/dup", func(c *Context, req *Empty) (*Empty, error) { return nil, nil }, Public())
	}}))
	if err == nil || !strings.Contains(err.Error(), "duplicate route") {
		t.Fatalf("want duplicate route error, got %v", err)
	}
}

// fnModule 用回调在 NewApp 注册期执行路由声明。
type fnModule struct {
	name string
	fn   func(r *Router)
}

func (m fnModule) Name() string     { return m.name }
func (m fnModule) Routes(r *Router) { m.fn(r) }

// ---- 鉴权 ----

type fakeVerifier struct {
	mu    sync.Mutex
	princ Principal
	err   error
	calls int
}

func (v *fakeVerifier) Verify(_ context.Context, _ *http.Request) (Principal, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.calls++
	if v.err != nil {
		return Principal{}, v.err
	}
	return v.princ, nil
}

func TestAuthRequirePerm(t *testing.T) {
	ver := &fakeVerifier{princ: Principal{
		Subject: "u1", Perms: map[string]struct{}{"orders:read": {}},
	}}
	a, r := testApp(t, WithAuthVerifier(ver))
	Get(r, "/orders/{id}", func(c *Context, req *getUserReq) (*getUserResp, error) {
		p, ok := c.Principal()
		if !ok || p.Subject != "u1" {
			t.Fatalf("principal missing: %v %v", p, ok)
		}
		return &getUserResp{ID: req.ID}, nil
	}, RequirePerm("orders:read"))
	h := a.Handler()

	rec := doReq(t, h, http.MethodGet, "/orders/9", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}

	ver.princ = Principal{Subject: "u1"}
	rec = doReq(t, h, http.MethodGet, "/orders/9", nil, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestAuthVerifierErrorMappedTo401(t *testing.T) {
	ver := &fakeVerifier{err: Forbiddenf("token expired")}
	a, r := testApp(t, WithAuthVerifier(ver))
	Get(r, "/secure", func(c *Context, req *Empty) (*Empty, error) { return nil, nil }, RequireAuth())
	rec := doReq(t, a.Handler(), http.MethodGet, "/secure", nil, nil)
	// Forbiddenf 是 403 语义，应原样映射而不是兜底 401。
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestStrictAuthRejectsUnsetEndpoints(t *testing.T) {
	_, err := NewApp(WithLogger(testLogger()), WithModules(fnModule{"wild", func(r *Router) {
		Get(r, "/wild", func(c *Context, req *Empty) (*Empty, error) { return nil, nil }) // 无策略
	}}))
	if err == nil || !strings.Contains(err.Error(), "strict auth policy violation") {
		t.Fatalf("want strict auth violation, got %v", err)
	}
	if !strings.Contains(err.Error(), "app_test.go") {
		t.Fatalf("violation must carry source location, got %v", err)
	}
}

func TestRequireAuthNeedsVerifier(t *testing.T) {
	_, err := NewApp(WithLogger(testLogger()), WithModules(fnModule{"secure", func(r *Router) {
		Get(r, "/secure", func(c *Context, req *Empty) (*Empty, error) { return nil, nil }, RequireAuth())
	}}))
	if err == nil || !strings.Contains(err.Error(), "WithAuthVerifier") {
		t.Fatalf("want missing verifier error, got %v", err)
	}
}

// ---- 响应形态 ----

func TestEnvelopeAndRawStatus(t *testing.T) {
	a, r := testApp(t, WithResponseEnvelope(true), WithServiceInfo("demo", "9.9.9"))
	Get(r, "/orders", func(c *Context, req *Empty) (*createOrderResp, error) {
		return &createOrderResp{ID: "x"}, nil
	}, Public())
	rec := doReq(t, a.Handler(), http.MethodGet, "/orders", nil, nil)
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode: %v", err)
	}
	data, ok := m["data"].(map[string]any)
	if !ok || data["id"] != "x" {
		t.Fatalf("envelope missing data: %s", rec.Body.String())
	}
}

func TestEmptyRespReturns204(t *testing.T) {
	a, r := testApp(t)
	Delete(r, "/cache", func(c *Context, req *Empty) (*Empty, error) { return nil, nil }, Public())
	rec := doReq(t, a.Handler(), http.MethodDelete, "/cache", nil, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rec.Code)
	}
}

func TestStatusCodeOptionOverridesDefault(t *testing.T) {
	a, r := testApp(t)
	Post(r, "/things", func(c *Context, req *createOrderReq) (*createOrderResp, error) {
		return &createOrderResp{ID: "t"}, nil
	}, Public(), StatusCode(http.StatusCreated))
	rec := doReq(t, a.Handler(), http.MethodPost, "/things", []byte(`{"sku":"ABC","qty":1}`), nil)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d", rec.Code)
	}
}

// ---- 错误映射与中间件 ----

func TestHandlerErrorMappedToStatus(t *testing.T) {
	a, r := testApp(t)
	Get(r, "/boom", func(c *Context, req *Empty) (*Empty, error) {
		return nil, NotFoundf("item %s", "x")
	}, Public())
	rec := doReq(t, a.Handler(), http.MethodGet, "/boom", nil, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rec.Code)
	}
	if msg := errBody(t, rec)["message"]; msg != "item x" {
		t.Fatalf("message = %v", msg)
	}
}

func TestMaxBodyBytes413(t *testing.T) {
	a, r := testApp(t, WithMaxBodyBytes(32))
	Post(r, "/orders", func(c *Context, req *createOrderReq) (*createOrderResp, error) {
		return &createOrderResp{}, nil
	}, Public())
	big := []byte(`{"sku":"` + strings.Repeat("A", 200) + `","qty":1}`)
	rec := doReq(t, a.Handler(), http.MethodPost, "/orders", big, nil)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if code := errBody(t, rec)["code"]; code != "PAYLOAD_TOO_LARGE" {
		t.Fatalf("code = %v", code)
	}
}

func TestPanicRecoveredAs500(t *testing.T) {
	a, r := testApp(t)
	Get(r, "/panic", func(c *Context, req *Empty) (*Empty, error) {
		panic("boom")
	}, Public())
	rec := doReq(t, a.Handler(), http.MethodGet, "/panic", nil, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d", rec.Code)
	}
	if code := errBody(t, rec)["code"]; code != "INTERNAL_ERROR" {
		t.Fatalf("code = %v", code)
	}
}

func TestEndpointTimeoutMaps504(t *testing.T) {
	a, r := testApp(t)
	Get(r, "/slow", func(c *Context, req *Empty) (*Empty, error) {
		<-c.Context().Done()
		return nil, c.Context().Err()
	}, Public(), Timeout(50*time.Millisecond))
	rec := doReq(t, a.Handler(), http.MethodGet, "/slow", nil, nil)
	if rec.Code != http.StatusGatewayTimeout {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
}

func TestRawEndpoint(t *testing.T) {
	a, r := testApp(t)
	Raw(r, http.MethodGet, "/raw", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("X-Tag", "raw")
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("brewing"))
	}), Public())
	rec := doReq(t, a.Handler(), http.MethodGet, "/raw", nil, nil)
	if rec.Code != http.StatusTeapot || rec.Header().Get("X-Tag") != "raw" {
		t.Fatalf("raw endpoint misbehaved: %d %v", rec.Code, rec.Header())
	}
}

// ---- 生命周期 ----

type lifeModule struct {
	name  string
	mu    *sync.Mutex
	order *[]string
	fail  bool
}

func (m *lifeModule) Name() string { return m.name }
func (m *lifeModule) Routes(r *Router) {
	Get(r, "/m/"+m.name, func(c *Context, req *Empty) (*Empty, error) { return nil, nil }, Public())
}
func (m *lifeModule) OnStart(_ context.Context) error {
	if m.fail {
		return fmt.Errorf("startup failed")
	}
	m.mu.Lock()
	*m.order = append(*m.order, "start:"+m.name)
	m.mu.Unlock()
	return nil
}
func (m *lifeModule) OnStop(_ context.Context) error {
	m.mu.Lock()
	*m.order = append(*m.order, "stop:"+m.name)
	m.mu.Unlock()
	return nil
}

func TestModuleLifecycleOrder(t *testing.T) {
	var mu sync.Mutex
	var order []string
	m1 := &lifeModule{name: "a", mu: &mu, order: &order}
	m2 := &lifeModule{name: "b", mu: &mu, order: &order}
	a, err := NewApp(WithLogger(testLogger()), WithModules(m1, m2))
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	ctx := context.Background()
	if err := a.StartModules(ctx); err != nil {
		t.Fatalf("StartModules: %v", err)
	}
	if err := a.StopModules(ctx); err != nil {
		t.Fatalf("StopModules: %v", err)
	}
	want := []string{"start:a", "start:b", "stop:b", "stop:a"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v want %v", order, want)
	}
}

func TestModuleStartFailureRollsBack(t *testing.T) {
	var mu sync.Mutex
	var order []string
	m1 := &lifeModule{name: "ok", mu: &mu, order: &order}
	m2 := &lifeModule{name: "bad", mu: &mu, order: &order, fail: true}
	a, err := NewApp(WithLogger(testLogger()), WithModules(m1, m2))
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	err = a.StartModules(context.Background())
	if err == nil || !strings.Contains(err.Error(), "startup failed") {
		t.Fatalf("want start failure, got %v", err)
	}
	if !strings.Contains(strings.Join(order, ","), "stop:ok") {
		t.Fatalf("rollback missing: %v", order)
	}
}

// ---- 元数据与系统端点 ----

func TestEndpointsMetaAndSystemRoutes(t *testing.T) {
	a, r := testApp(t, WithServiceInfo("meta-svc", "1.2.3"), WithSecuritySchemes(SecurityScheme{Name: "demo-key", Type: "apiKey", In: "header", ParamName: "X-Demo-Key"}))
	Get(r, "/users/{id}", func(c *Context, req *getUserReq) (*getUserResp, error) {
		return &getUserResp{}, nil
	}, Public(), Tags("users"), Errors("USER_GONE"))
	metas := a.Endpoints()
	if len(metas) != 1 {
		t.Fatalf("metas = %d", len(metas))
	}
	m := metas[0]
	if m.Method != "GET" || m.Pattern != "/users/{id}" || m.AuthPolicy != "public" {
		t.Fatalf("bad meta: %+v", m)
	}
	if m.ReqType == "" || m.ReqSchema == nil {
		t.Fatalf("missing schema: %+v", m)
	}
	if m.SourceFile == "" || m.SourceLine == 0 {
		t.Fatalf("missing source location: %+v", m)
	}

	h := a.Handler()
	rec := doReq(t, h, http.MethodGet, "/healthz", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("healthz status = %d", rec.Code)
	}
	rec = doReq(t, h, http.MethodGet, "/docs", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("docs status = %d", rec.Code)
	}
	rec = doReq(t, h, http.MethodGet, "/docs/openapi.json", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("openapi status = %d", rec.Code)
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("openapi not json: %v", err)
	}
	if doc["openapi"] == "" {
		t.Fatal("openapi version missing")
	}
}

func TestReadyzReflectsDrain(t *testing.T) {
	a, r := testApp(t)
	Get(r, "/ping", func(c *Context, req *Empty) (*Empty, error) { return nil, nil }, Public())
	h := a.Handler()
	rec := doReq(t, h, http.MethodGet, "/readyz", nil, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("not-started readyz must 503, got %d body=%s", rec.Code, rec.Body.String())
	}
	a.ready.Store(true)
	rec = doReq(t, h, http.MethodGet, "/readyz", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("ready readyz must 200, got %d body=%s", rec.Code, rec.Body.String())
	}
}

type cleanupModule struct {
	fnModule
	stop func(context.Context) error
}

func (m cleanupModule) OnStop(ctx context.Context) error { return m.stop(ctx) }

func TestStopOnlyModule(t *testing.T) {
	calls := 0
	db := cleanupModule{fnModule{"db", func(*Router) {}}, func(ctx context.Context) error {
		calls++
		if _, ok := ctx.Deadline(); !ok {
			t.Error("missing shutdown budget")
		}
		return fmt.Errorf("db close")
	}}
	if _, err := NewApp(WithModules(db), WithModules(db)); err == nil {
		t.Error("duplicate module across options accepted")
	}
	a, _ := testApp(t, WithModules(db))
	if err := a.StartModules(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := a.StopModules(ctx); err == nil || !strings.Contains(err.Error(), "db close") {
		t.Errorf("close error lost: %v", err)
	}
	a, _ = testApp(t, WithModules(db, &lifeModule{name: "bad", fail: true}))
	if err := a.StartModules(t.Context()); err == nil || !strings.Contains(err.Error(), "startup failed") || !strings.Contains(err.Error(), "db close") {
		t.Errorf("startup/rollback errors lost: %v", err)
	}
	if calls != 2 {
		t.Errorf("normal stop and rollback: %d calls, want 2", calls)
	}
}

func TestEndpointSnapshot(t *testing.T) {
	a, r := testApp(t)
	Post(r, "/orders", func(*Context, *createOrderReq) (*getUserResp, error) { return nil, nil },
		RequirePerm("write"), Tags("orders"), Errors("BAD_ORDER"))
	m := a.Endpoints()[0]
	m.RequiredPerms[0], m.Tags[0], m.DeclaredErrors[0] = "x", "x", "x"
	m.ReqSchema["required"].([]string)[0] = "x"
	delete(m.RespSchema["properties"].(map[string]any), "id")
	got := a.Endpoints()[0]
	if got.RequiredPerms[0] != "write" || got.Tags[0] != "orders" || got.DeclaredErrors[0] != "BAD_ORDER" ||
		got.ReqSchema["required"].([]string)[0] != "sku" || got.RespSchema["properties"].(map[string]any)["id"] == nil {
		t.Error("mutating a snapshot changed the registered route")
	}
	if got.RespType == "" {
		t.Error("missing response type")
	}
}

func TestParameterInGroupPrefix(t *testing.T) {
	app, err := NewApp(WithModules(fnModule{"users", func(r *Router) {
		Get(r.Group("/v1").Group("/users/{id}"), "/name", func(_ *Context, req *getUserReq) (*getUserResp, error) {
			return &getUserResp{ID: req.ID}, nil
		}, Public())
	}}))
	if err != nil {
		t.Fatal(err)
	}
	rec := doReq(t, app, http.MethodGet, "/v1/users/42/name", nil, nil)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"id":42`) {
		t.Fatal(rec.Body.String())
	}
}

func TestRawFlushAndPrincipal(t *testing.T) {
	verifier := &fakeVerifier{princ: Principal{Subject: "alice", Perms: map[string]struct{}{"stream:read": {}}}}
	var outerPrincipal Principal
	var outerHas bool
	outerMW := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r)
			outerPrincipal, outerHas = PrincipalFromContext(r.Context())
		})
	}
	a, err := NewApp(
		WithLogger(testLogger()),
		WithAuthVerifier(verifier),
		WithMiddleware(outerMW),
		WithModules(fnModule{"raw", func(r *Router) {
			Raw(r, http.MethodGet, "/stream", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				p, ok := PrincipalFromContext(req.Context())
				if !ok || p.Subject != "alice" {
					http.Error(w, "missing principal", http.StatusInternalServerError)
					return
				}
				rc := http.NewResponseController(w)
				if ferr := rc.Flush(); ferr != nil {
					http.Error(w, "flush failed: "+ferr.Error(), http.StatusInternalServerError)
					return
				}
				_, _ = w.Write([]byte("ok:" + p.Subject))
			}), RequireAuth())
		}}),
	)
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	rec := doReq(t, a.Handler(), http.MethodGet, "/stream", nil, nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "ok:alice" {
		t.Fatalf("status=%d body=%q", rec.Code, rec.Body.String())
	}
	if !rec.Flushed {
		t.Fatal("expected ResponseController.Flush() to flush underlying recorder")
	}
	if !outerHas || outerPrincipal.Subject != "alice" {
		t.Fatalf("outer middleware principal = (%+v, %v), want alice", outerPrincipal, outerHas)
	}

	// Standalone ContextWithPrincipal / PrincipalFromContext fallback (no requestState).
	ctx := ContextWithPrincipal(context.Background(), Principal{Subject: "bob"})
	if p, ok := PrincipalFromContext(ctx); !ok || p.Subject != "bob" {
		t.Fatalf("standalone PrincipalFromContext = (%+v, %v), want bob", p, ok)
	}
	if _, ok := PrincipalFromContext(nil); ok {
		t.Fatal("expected false for nil context")
	}
}

func TestAuthGateOverridesPreAuthContextPrincipal(t *testing.T) {
	verifier := &fakeVerifier{princ: Principal{Subject: "alice", Perms: map[string]struct{}{"read": {}}}}
	var globalAfter Principal
	var globalAfterOK bool
	globalMW := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			next.ServeHTTP(w, r)
			globalAfter, globalAfterOK = PrincipalFromContext(r.Context())
		})
	}
	preAuthMW := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := ContextWithPrincipal(r.Context(), Principal{Subject: "spoofed"})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}

	a, err := NewApp(
		WithLogger(testLogger()),
		WithAuthVerifier(verifier),
		WithMiddleware(globalMW),
		WithModules(fnModule{"auth", func(r *Router) {
			g := r.Group("/g", preAuthMW)
			Raw(g, http.MethodGet, "/raw", http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				p, ok := PrincipalFromContext(req.Context())
				if !ok || p.Subject != "alice" {
					http.Error(w, fmt.Sprintf("got (%+v, %v)", p, ok), http.StatusInternalServerError)
					return
				}
				_, _ = w.Write([]byte(p.Subject))
			}), RequireAuth())
			Get(g, "/typed", func(c *Context, _ *Empty) (*Empty, error) {
				cp, ok := c.Principal()
				if !ok || cp.Subject != "alice" {
					return nil, Invalidf("c.Principal = (%+v, %v)", cp, ok)
				}
				cc, ok := PrincipalFromContext(c.Context())
				if !ok || cc.Subject != "alice" {
					return nil, Invalidf("c.Context principal = (%+v, %v)", cc, ok)
				}
				cr, ok := PrincipalFromContext(c.Request().Context())
				if !ok || cr.Subject != "alice" {
					return nil, Invalidf("c.Request().Context principal = (%+v, %v)", cr, ok)
				}
				return nil, nil
			}, RequireAuth())
		}}),
	)
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}

	rec := doReq(t, a.Handler(), http.MethodGet, "/g/raw", nil, nil)
	if rec.Code != http.StatusOK || rec.Body.String() != "alice" {
		t.Fatalf("raw status=%d body=%q, want 200 alice", rec.Code, rec.Body.String())
	}
	if !globalAfterOK || globalAfter.Subject != "alice" {
		t.Fatalf("global middleware after raw = (%+v, %v), want alice", globalAfter, globalAfterOK)
	}

	globalAfter, globalAfterOK = Principal{}, false
	rec = doReq(t, a.Handler(), http.MethodGet, "/g/typed", nil, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("typed status=%d body=%s, want 204", rec.Code, rec.Body.String())
	}
	if !globalAfterOK || globalAfter.Subject != "alice" {
		t.Fatalf("global middleware after typed = (%+v, %v), want alice", globalAfter, globalAfterOK)
	}
}

func TestErrorImmutabilityAndResolvePrecedence(t *testing.T) {
	sentinel := NewError(KindNotFound, "ITEM_MISSING", "item missing")
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			hint := fmt.Sprintf("hint-%d", n)
			got := sentinel.WithHint(hint)
			if got.Hint != hint {
				t.Errorf("got hint %q want %q", got.Hint, hint)
			}
			_ = sentinel.WithCause(fmt.Errorf("cause-%d", n))
			_ = sentinel.WithViolations(FieldViolation{Field: "f", Rule: "r", Message: hint})
		}(i)
	}
	wg.Wait()
	if sentinel.Hint != "" || sentinel.Cause != nil || len(sentinel.Fields) != 0 {
		t.Fatalf("sentinel was mutated: %+v", sentinel)
	}

	bizTimeout := NewError(KindConflict, "UPSTREAM_LOCK_TIMEOUT", "lock timed out").WithCause(context.DeadlineExceeded)
	ge, status := resolveError(bizTimeout, nil)
	if status != http.StatusConflict || ge.Code != "UPSTREAM_LOCK_TIMEOUT" {
		t.Fatalf("business *Error wrapping DeadlineExceeded overwritten: status=%d ge=%+v", status, ge)
	}
	bizCancel := NewError(KindInvalidArgument, "ABORTED_BY_RULE", "rule aborted").WithCause(context.Canceled)
	ge, status = resolveError(bizCancel, nil)
	if status != http.StatusBadRequest || ge.Code != "ABORTED_BY_RULE" {
		t.Fatalf("business *Error wrapping Canceled overwritten: status=%d ge=%+v", status, ge)
	}
}
