package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// ---- App 访问器 ----

func TestAppAccessors(t *testing.T) {
	a, r := testApp(t)
	Get(r, "/x", func(c *Context, q *Empty) (*Empty, error) { return nil, nil }, Public())
	if a.Addr() != ":8080" {
		t.Fatalf("default addr = %q", a.Addr())
	}
	if a.Ready() {
		t.Fatal("must not be ready before Run")
	}
	if h := a.Handler(); h == nil {
		t.Fatal("Handler() must not be nil")
	}
	// Endpoints 只含业务路由（系统路由不入表）。
	if got := len(a.Endpoints()); got != 1 {
		t.Fatalf("endpoints = %d", got)
	}
}

// ---- Option 覆盖 ----

func TestOptionsConstruction(t *testing.T) {
	opts := []Option{
		WithAddr("127.0.0.1:0"),
		WithShutdownTimeout(2 * time.Second),
		WithServerTimeouts(3*time.Second, 4*time.Second, 5*time.Second, 6*time.Second),
		WithMaxHeaderBytes(1 << 20),
		WithDrainDelay(10 * time.Millisecond),
		WithResponseEnvelope(true),
		WithServiceInfo("opts-svc", "0.1.0"),
		WithStrictAuth(true),
	}
	a, err := NewApp(append(opts, WithLogger(testLogger()))...)
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	_ = a
}

func TestOptionValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		opt  Option
		sub  string
	}{
		{"addr", WithAddr(""), "non-empty address"},
		{"logger", WithLogger(nil), "non-nil"},
		{"shutdown", WithShutdownTimeout(0), "positive duration"},
		{"server timeouts", WithServerTimeouts(1, 1, 1, 0), "all four positive"},
		{"body limit", WithMaxBodyBytes(-1), "positive limit"},
		{"header limit", WithMaxHeaderBytes(0), "positive limit"},
		{"nil middleware", WithMiddleware(nil), "non-nil middleware"},
		{"nil mapper", WithErrorMapper(nil), "non-nil mapper"},
		{"nil verifier", WithAuthVerifier(nil), "non-nil verifier"},
		{"drain", WithDrainDelay(-1), "non-negative"},
	}
	for _, tc := range cases {
		_, err := NewApp(WithLogger(testLogger()), tc.opt)
		if err == nil || !strings.Contains(err.Error(), tc.sub) {
			t.Errorf("%s: err = %v want contains %q", tc.name, err, tc.sub)
		}
	}
	// nil 选项应被跳过。
	if _, err := NewApp(nil, WithLogger(testLogger())); err != nil {
		t.Fatalf("nil option must be skipped: %v", err)
	}
	// 重复模块名。
	dup := &fnModule{name: "same", fn: func(*Router) {}}
	_, err := NewApp(WithLogger(testLogger()), WithModules(dup, &fnModule{name: "same", fn: func(*Router) {}}))
	if err == nil || !strings.Contains(err.Error(), "duplicate module name") {
		t.Fatalf("dup module err = %v", err)
	}
	// 空模块名 / nil 模块。
	_, err = NewApp(WithLogger(testLogger()), WithModules(&fnModule{name: "  ", fn: func(*Router) {}}))
	if err == nil || !strings.Contains(err.Error(), "empty name") {
		t.Fatalf("empty name err = %v", err)
	}
	_, err = NewApp(WithLogger(testLogger()), WithModules(nil))
	if err == nil || !strings.Contains(err.Error(), "is nil") {
		t.Fatalf("nil module err = %v", err)
	}
}

// ---- 用户中间件顺序 ----

func TestWithMiddlewareExecutionOrder(t *testing.T) {
	tag := func(digit string) Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				cur := w.Header().Get("X-Order")
				w.Header().Set("X-Order", cur+digit)
				next.ServeHTTP(w, req)
			})
		}
	}
	a, r := testApp(t, WithMiddleware(tag("1"), tag("2")))
	Get(r, "/x", func(c *Context, q *Empty) (*Empty, error) {
		c.ResponseHeader().Set("X-Order", c.ResponseHeader().Get("X-Order")+"3")
		return nil, nil
	}, Public())
	rec := doReq(t, a.Handler(), http.MethodGet, "/x", nil, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("status = %d", rec.Code)
	}
	// 先注册的中间件在外层先执行（内置中间件在最外，此处只看用户链顺序）。
	if got := rec.Header().Get("X-Order"); got != "123" {
		t.Fatalf("order = %q want 123", got)
	}
}

// ---- 错误映射 ----

type teapotError struct{ msg string }

func (e teapotError) Error() string { return e.msg }

func TestWithErrorMapper(t *testing.T) {
	a, r := testApp(t, WithErrorMapper(func(err error) *Error {
		var tp teapotError
		if errors.As(err, &tp) {
			return NewError(KindInvalidArgument, "TEAPOT_REQUIRED", tp.msg)
		}
		return nil
	}))
	Get(r, "/tp", func(c *Context, q *Empty) (*Empty, error) {
		return nil, teapotError{msg: "short and stout"}
	}, Public())
	rec := doReq(t, a.Handler(), http.MethodGet, "/tp", nil, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	if code := errBody(t, rec)["code"]; code != "TEAPOT_REQUIRED" {
		t.Fatalf("code = %v", code)
	}
}

// ---- HealthChecker（Module 可选实现） ----

type healthMod struct {
	name  string
	mu    sync.Mutex
	down  error
	route bool
}

func (m *healthMod) Name() string { return m.name }
func (m *healthMod) Routes(r *Router) {
	if m.route {
		Get(r, "/hm/"+m.name, func(c *Context, q *Empty) (*Empty, error) { return nil, nil }, Public())
	}
}
func (m *healthMod) Health(context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.down
}

func TestReadyzWithCheckers(t *testing.T) {
	bad := &healthMod{name: "db: primary", down: errors.New("db not ok")}
	a, err := NewApp(WithLogger(testLogger()), WithModules(bad))
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	a.ready.Store(true)
	h := a.Handler()

	rec := doReq(t, h, http.MethodGet, "/readyz", nil, nil)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	var m map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if m["status"] != "degraded" || m["ready"] != false {
		t.Fatalf("body = %v", m)
	}
	checks, _ := m["checks"].(map[string]any)
	if checks["db: primary"] != "db not ok" {
		t.Fatalf("checks = %v", checks)
	}

	bad.mu.Lock()
	bad.down = nil
	bad.mu.Unlock()
	rec = doReq(t, h, http.MethodGet, "/readyz", nil, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("recovered: status = %d body=%s", rec.Code, rec.Body.String())
	}
}

type panicChecker struct{ *healthMod }

func (panicChecker) Health(context.Context) error { panic("private detail") }

func TestReadyzIsolatesPanickingChecker(t *testing.T) {
	a, _ := testApp(t, WithModules(panicChecker{&healthMod{name: "db"}}, &healthMod{name: "cache"}))
	a.SetReady(true)
	rec := doReq(t, a, http.MethodGet, "/readyz", nil, nil)
	var body healthStatus
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusServiceUnavailable || body.Ready || body.Checks["db"] != "health check failed" || body.Checks["cache"] != "ok" {
		t.Fatalf("status = %d, body = %+v", rec.Code, body)
	}
}

// ---- Run 生命周期 ----

func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	if err := l.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	return port
}

func pollURL(t *testing.T, url string, wantCode int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == wantCode {
				return
			}
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("url %s never returned %d", url, wantCode)
}

func TestRunServeAndGracefulShutdown(t *testing.T) {
	port := freePort(t)
	a, err := NewApp(
		WithLogger(testLogger()),
		WithAddr(fmt.Sprintf("127.0.0.1:%d", port)),
		WithShutdownTimeout(5*time.Second),
		WithServerTimeouts(time.Second, 2*time.Second, 3*time.Second, 4*time.Second),
		WithDrainDelay(20*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	var runErr error
	done := make(chan struct{})
	go func() {
		runErr = a.Run(context.Background())
		close(done)
	}()

	// 服务就绪：/healthz 200、/readyz 200（无探针模块）。
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	pollURL(t, base+"/healthz", http.StatusOK)
	pollURL(t, base+"/readyz", http.StatusOK)

	deadline := time.Now().Add(5 * time.Second)
	for !a.Ready() {
		if time.Now().After(deadline) {
			t.Fatal("Run never became ready")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// SIGTERM 触发优雅退出。
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatalf("kill: %v", err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after SIGTERM")
	}
	if runErr != nil {
		t.Fatalf("Run error: %v", runErr)
	}
	if a.Ready() {
		t.Fatal("ready must be cleared after shutdown")
	}
}

func TestRunListenFailure(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer l.Close() //nolint:errcheck
	a, err := NewApp(WithAddr(l.Addr().String()), WithLogger(testLogger()))
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	if err := a.Run(context.Background()); err == nil ||
		!strings.Contains(err.Error(), "listen on") {
		t.Fatalf("Run err = %v want listen failure", err)
	}
}

func TestRunContextCanceled(t *testing.T) {
	port := freePort(t)
	a, err := NewApp(WithAddr(fmt.Sprintf("127.0.0.1:%d", port)), WithLogger(testLogger()))
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()

	pollURL(t, fmt.Sprintf("http://127.0.0.1:%d/healthz", port), http.StatusOK)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Run ctx cancel error: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return after ctx cancel")
	}
}

// ---- 并发安全冒烟：同一 Handler 下并发请求 + Context 池复用 ----

func TestConcurrentRequests(t *testing.T) {
	a, r := testApp(t)
	Get(r, "/users/{id}", func(c *Context, q *getUserReq) (*getUserResp, error) {
		return &getUserResp{ID: q.ID, Ver: q.Ver}, nil
	}, Public())
	Post(r, "/orders", func(c *Context, q *createOrderReq) (*createOrderResp, error) {
		return &createOrderResp{ID: q.SKU}, nil
	}, Public())
	h := a.Handler()

	var wg sync.WaitGroup
	errs := make(chan error, 200)
	for i := 1; i <= 50; i++ { // 从 1 开始：id=0 会命中 required 零值校验
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			rec := doReq(t, h, http.MethodGet, fmt.Sprintf("/users/%d?ver=v%d", n, n), nil, nil)
			if rec.Code != http.StatusOK {
				errs <- fmt.Errorf("GET status %d", rec.Code)
				return
			}
			var got getUserResp
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				errs <- err
				return
			}
			if got.ID != int64(n) || got.Ver != fmt.Sprintf("v%d", n) {
				errs <- fmt.Errorf("cross-talk: %+v (want n=%d)", got, n)
			}
		}(i)
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			rec := doReq(t, h, http.MethodPost, "/orders",
				[]byte(fmt.Sprintf(`{"sku":"SKU%d","qty":1}`, n)), nil)
			if rec.Code != http.StatusOK {
				errs <- fmt.Errorf("POST status %d body=%s", rec.Code, rec.Body.String())
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

func TestRunListenFailureStopsWithBudget(t *testing.T) {
	stopErr := errors.New("close failed")
	db := cleanupModule{fnModule{"db", func(*Router) {}}, func(ctx context.Context) error {
		if _, ok := ctx.Deadline(); !ok {
			t.Error("unbounded cleanup after listener failure")
		}
		return stopErr
	}}
	app, _ := testApp(t, WithModules(db), WithAddr("missing-port"))
	if err := app.Run(t.Context()); !errors.Is(err, stopErr) || !strings.Contains(err.Error(), "listen on") {
		t.Fatalf("listen or cleanup error lost: %v", err)
	}
}

func TestMiddlewareBuiltOncePerApp(t *testing.T) {
	calls := 0
	app, _ := testApp(t, WithMiddleware(func(next http.Handler) http.Handler {
		calls++
		return next
	}))
	for _, h := range []http.Handler{app, app.Handler(), app} {
		if got := doReq(t, h, http.MethodGet, "/healthz", nil, nil).Code; got != http.StatusOK {
			t.Fatalf("healthz status = %d", got)
		}
	}
	if calls != 1 {
		t.Fatalf("middleware built %d times, want 1", calls)
	}
}
