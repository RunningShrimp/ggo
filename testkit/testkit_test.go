package testkit

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core"
)

// ---- 测试夹具：最小订单模块 ----

type orderReq struct {
	ID   string `bind:"path:id"`
	Note string `json:"note"`
}

type orderResp struct {
	ID   string `json:"id"`
	Note string `json:"note"`
}

type emptyReq struct{}

// createReq 是 POST /orders 的请求体：无路径参数。
type createReq struct {
	Note string `json:"note"`
}

type pingResp struct {
	Subject string `json:"subject"`
}

// orderModule 覆盖三类鉴权策略与一个带 Errors 声明的端点。
type orderModule struct{}

func (orderModule) Name() string { return "orders" }

func (orderModule) Routes(r *core.Router) {
	core.Get[orderReq, orderResp](r, "/orders/{id}",
		func(_ *core.Context, req *orderReq) (*orderResp, error) {
			return &orderResp{ID: req.ID, Note: "n"}, nil
		}, core.Public())

	core.Get[emptyReq, pingResp](r, "/auth/ping",
		func(c *core.Context, _ *emptyReq) (*pingResp, error) {
			p, _ := c.Principal()
			return &pingResp{Subject: p.Subject}, nil
		}, core.RequireAuth())

	core.Post[createReq, orderResp](r, "/orders",
		func(_ *core.Context, req *createReq) (*orderResp, error) {
			return &orderResp{ID: "new", Note: req.Note}, nil
		}, core.RequirePerm("orders:write"))

	// 返回未在 Errors(...) 清单声明的业务码 → 契约漂移检测用。
	core.Get[orderReq, orderResp](r, "/drift/{id}",
		func(_ *core.Context, _ *orderReq) (*orderResp, error) {
			return nil, core.NewError(core.KindNotFound, "UNDECLARED_X", "boom")
		}, core.Public(), core.Errors("OTHER_X"))

	// 返回已声明业务码 → 漂移校验通过。
	core.Get[orderReq, orderResp](r, "/declared/{id}",
		func(_ *core.Context, _ *orderReq) (*orderResp, error) {
			return nil, core.NewError(core.KindNotFound, "DECLARED_X", "boom")
		}, core.Public(), core.Errors("DECLARED_X"))
}

// lifecycleModule 验证 testkit 启停钩子接线。
type lifecycleModule struct {
	started bool
	stopped bool
}

func (*lifecycleModule) Name() string                    { return "lifecycle" }
func (*lifecycleModule) Routes(*core.Router)             {}
func (m *lifecycleModule) OnStart(context.Context) error { m.started = true; return nil }
func (m *lifecycleModule) OnStop(context.Context) error  { m.stopped = true; return nil }

// fakeTB 承接断言器 Fatal，验证契约漂移与错误分支。
type fakeTB struct {
	fatalCalled bool
	msg         string
}

func (f *fakeTB) Fatalf(format string, args ...any) {
	f.fatalCalled = true
	f.msg = format
	_ = args
}
func (f *fakeTB) Errorf(string, ...any) {}

// ---- 用例 ----

func TestTestAppInMemoryRoundTrip(t *testing.T) {
	t.Parallel()
	ta := NewApp(t, orderModule{})

	res := ta.Get("/orders/o-123").Do()
	res.AssertStatus(http.StatusOK).AssertJSONPath("id", "o-123")

	var got orderResp
	res.Decode(&got)
	if got.ID != "o-123" || got.Note != "n" {
		t.Fatalf("Decode: got %+v", got)
	}
}

func TestTestAppIdentitySimulation(t *testing.T) {
	t.Parallel()
	ta := NewApp(t, orderModule{})

	// AsUser 注入身份头 → RequireAuth 端点可见主体。
	ta.Get("/auth/ping").AsUser("u-1", "orders:write").
		Do().AssertStatus(http.StatusOK).AssertJSONPath("subject", "u-1")

	// Anonymous → 401 结构化错误。
	ta.Get("/auth/ping").Anonymous().
		Do().AssertStatus(http.StatusUnauthorized).AssertErrorCode("UNAUTHENTICATED")
}

func TestTestAppPermGate(t *testing.T) {
	t.Parallel()
	ta := NewApp(t, orderModule{})

	ta.Post("/orders").AsUser("u-2", "orders:write").
		JSON(createReq{Note: "hi"}).
		Do().AssertStatus(http.StatusOK).AssertJSONPath("note", "hi")

	// 缺权限 → 403。
	ta.Post("/orders").AsUser("u-3").JSON(createReq{}).
		Do().AssertStatus(http.StatusForbidden).AssertErrorCode("FORBIDDEN")
}

func TestTestAppJSONBodyBind(t *testing.T) {
	t.Parallel()
	ta := NewApp(t, orderModule{})

	// JSON 请求体绑定 + 校验（Note 无 required 标签，仅验证通路）。
	ta.Post("/orders").AsUser("u-4", "orders:write").
		JSON(map[string]any{"note": "中文备注"}).
		Do().AssertStatus(http.StatusOK).AssertJSONPath("note", "中文备注")
}

func TestAssertErrorCodeContractDrift(t *testing.T) {
	t.Parallel()
	ta := NewApp(t, orderModule{})

	// 未声明码 → AssertErrorCode 必须 Fatal 报契约漂移。
	res := ta.Get("/drift/x").Do()
	if res.Status() != http.StatusNotFound {
		t.Fatalf("status: %d", res.Status())
	}
	probe := &fakeTB{}
	res.a = probe
	res.AssertErrorCode("UNDECLARED_X")
	if !probe.fatalCalled {
		t.Fatal("expected contract-drift Fatal, got none")
	}

	// 已声明码 → 通过，无 Fatal。
	res2 := ta.Get("/declared/y").Do()
	probe2 := &fakeTB{}
	res2.a = probe2
	res2.AssertErrorCode("DECLARED_X")
	if probe2.fatalCalled {
		t.Fatalf("declared code should pass, got Fatal: %s", probe2.msg)
	}
}

type dispatchModule struct{}

func (dispatchModule) Name() string { return "dispatch" }
func (dispatchModule) Routes(r *core.Router) {
	register := func(method, pattern string, status int) {
		core.Raw(r, method, pattern, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}), core.Public(), core.StatusCode(status))
	}
	register("GET", "/orders/{id}", 200)
	register("GET", "/orders/latest", 202)
	register("HEAD", "/orders/latest", 204)
	register("POST", "/orders/new", 201)
	register("GET", "/files/{p...}", 200)
	register("GET", "/orders/{$}", 200)
}

func TestAssertionUsesDispatchedEndpoint(t *testing.T) {
	t.Parallel()
	app := NewApp(t, dispatchModule{})
	for _, tc := range []struct {
		method, path string
		status       int
		want         string
	}{
		{"GET", "/orders/latest?full=1", 202, "GET /orders/latest"},
		{"HEAD", "/orders/latest", 204, "HEAD /orders/latest"},
		{"HEAD", "/orders/o-1", 200, "GET /orders/{id}"},
		{"GET", "/orders/new", 405, ""},
		{"POST", "/orders/new", 201, "POST /orders/new"},
		{"GET", "/orders/o-1/sub", 404, ""},
		{"GET", "/orders/", 200, "GET /orders/{$}"},
		{"GET", "/files/a/b/c", 200, "GET /files/{p...}"},
		{"GET", "/", 404, ""},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			res := newRequest(app, tc.method, tc.path).Do()
			got := ""
			if m := res.endpoint; m != nil {
				got = m.Method + " " + m.Pattern
			}
			if res.Status() != tc.status || got != tc.want {
				t.Fatalf("got %d %q, want %d %q", res.Status(), got, tc.status, tc.want)
			}
		})
	}
	for _, path := range []string{"/orders", "/files"} {
		res := app.Get(path).Do()
		if (res.Status() != 301 && res.Status() != 307) || res.Header().Get("Location") != path+"/" {
			t.Errorf("expected slash redirect for %s, got %v", path, res)
		}
	}
}

func TestTestAppModuleLifecycle(t *testing.T) {
	t.Parallel()
	mod := &lifecycleModule{}
	NewApp(t, mod)
	if !mod.started {
		t.Fatal("OnStart not called by testkit")
	}
	if err := mod.OnStop(context.Background()); err != nil {
		t.Fatalf("OnStop: %v", err)
	}
	if !mod.stopped {
		t.Fatal("OnStop not wired")
	}
}

func TestFakeClockDeterminism(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	fc := NewFakeClock(t0)
	if !fc.Now().Equal(t0) {
		t.Fatalf("Now: %v", fc.Now())
	}
	fc.Advance(90 * time.Minute)
	if got := fc.Now(); !got.Equal(t0.Add(90 * time.Minute)) {
		t.Fatalf("Advance: %v", got)
	}
	fc.Set(t0)
	if !fc.Now().Equal(t0) {
		t.Fatalf("Set: %v", fc.Now())
	}
}

func TestTestAppEnvelopeMode(t *testing.T) {
	t.Parallel()
	ta := NewAppWithOptions(t, core.WithModules(orderModule{}), core.WithResponseEnvelope(true))

	ta.Get("/orders/e-1").Do().
		AssertStatus(http.StatusOK).
		AssertJSONPath("data.id", "e-1")

	var got orderResp
	ta.Get("/orders/e-2").Do().Decode(&got)
	if got.ID != "e-2" {
		t.Fatalf("Decode envelope unwrap: %+v", got)
	}
}

func TestTestAppParallelRequests(t *testing.T) {
	t.Parallel()
	ta := NewApp(t, orderModule{})

	var wg sync.WaitGroup
	ids := []string{"a", "b", "c", "d", "e", "f", "g", "h"}
	for _, id := range ids {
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
	ta := NewApp(t, orderModule{})

	ta.Get("/nope").Do().AssertStatus(http.StatusNotFound)
	ta.Delete("/auth/ping").Do().AssertStatus(http.StatusMethodNotAllowed)
}

// ctxCaptureModule 捕获 OnStart 收到的 ctx（回归：模块启动 ctx 必须活过构造返回）。
type ctxCaptureModule struct {
	mu   sync.Mutex
	ctx  context.Context
	got  bool
	done bool // Cleanup 后置位，验证 OnStop 仍被调用
}

func (*ctxCaptureModule) Name() string        { return "ctx-capture" }
func (*ctxCaptureModule) Routes(*core.Router) {}
func (m *ctxCaptureModule) OnStart(ctx context.Context) error {
	m.mu.Lock()
	m.ctx, m.got = ctx, true
	m.mu.Unlock()
	return nil
}
func (m *ctxCaptureModule) OnStop(context.Context) error {
	m.mu.Lock()
	m.done = true
	m.mu.Unlock()
	return nil
}
func (m *ctxCaptureModule) snapshot() (context.Context, bool, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.ctx, m.got, m.done
}

// TestModuleStartContextStaysAlive 回归：NewAppWithOptions 返回后，传给模块
// OnStart 的 ctx 必须仍然存活（对齐 core.App.Run 的 app-lifetime 语义）。
// 历史缺陷：startCtx 用 5s WithTimeout + defer cancel，构造函数返回即取消，
// 长期持有该 ctx 的模块（kit/jobs.Worker 工作循环）在测试里静默死亡——
// 入队成功、无人消费、OnStop 还报成功，症状极具迷惑性。
func TestModuleStartContextStaysAlive(t *testing.T) {
	t.Parallel()
	mod := &ctxCaptureModule{}
	_ = NewApp(t, mod)

	ctx, got, _ := mod.snapshot()
	if !got || ctx == nil {
		t.Fatal("OnStart not called by testkit")
	}
	select {
	case <-ctx.Done():
		t.Fatalf("module start ctx canceled right after NewAppWithOptions: %v", ctx.Err())
	default:
		// 期望路径：ctx 仍存活
	}
}
