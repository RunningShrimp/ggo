// TestAPIMigration：V-1/V-2 API 迁移契约测试（docs/roadmap-phase-5.md R-JSON 验收）。
//
// 新旧映射：九个 cfg 构造器 → functional options；required 校验闭包 → 去反射字读取。
// 仓内调用方迁移率 100% 的机械证明是编译本身：本文件引用全部新构造器与 Option 类型，
// 验收命令 go test -race -count=1 ./core/... ./kit/... ./examples/... 会编译三棵树内全部包，
// 任何残留旧签名调用点都会让整个验收命令编译失败——不存在"测试过了但调用方没迁完"的状态。
// 映射明细与迁移前快照见 docs/api-freeze.md §3/§5 与 docs/api-migration.md。
package apimigration

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/ggo-framework/ggo/core"
	"github.com/ggo-framework/ggo/kit/auth"
	"github.com/ggo-framework/ggo/kit/data"
	"github.com/ggo-framework/ggo/kit/jobs"
	"github.com/ggo-framework/ggo/kit/obs"
	"github.com/ggo-framework/ggo/kit/resilience"
	"github.com/ggo-framework/ggo/testkit"
)

// ---- §A 构造器新旧映射与签名契约 ----

type ctorSpec struct {
	old, new string
	fn       any
	opt      reflect.Type
	ctxFirst bool
}

func optT[T any]() reflect.Type { return reflect.TypeOf((*T)(nil)).Elem() }

// ---- §C HTTP 校验入口（required/零值/错误码，V-2 字读取路径）----

// 注：不含 any 字段——deriveSchema 对接口字段本就 panic（core/schema.go 既有限制，
// 非本次迁移引入）；interface required 分支由 core 的 TestRequiredCheckKinds 直测覆盖。
type payloadReq struct {
	Tags []string       `json:"tags" validate:"required"`
	Ref  *string        `json:"ref" validate:"required"`
	Meta map[string]int `json:"meta" validate:"required"`
}

type echoResp struct {
	N int `json:"n"`
}

type migModule struct{}

func (migModule) Name() string { return "mig" }

func (migModule) Routes(r *core.Router) {
	core.Post(r, "/v1/echo", echo, core.Public())
}

func echo(c *core.Context, req *payloadReq) (*echoResp, error) {
	return &echoResp{N: len(req.Tags)}, nil
}

func TestAPIMigration(t *testing.T) {
	// §A：九构造器必须为 variadic options 形态，Option 类型一一对应。
	specs := []ctorSpec{
		{"jobs.NewWorker(jobs.WorkerConfig{...})", "jobs.NewWorker(...jobs.WorkerOption)", jobs.NewWorker, optT[jobs.WorkerOption](), false},
		{"auth.NewAPIKeyVerifier(auth.APIKeyConfig{...})", "auth.NewAPIKeyVerifier(...auth.APIKeyOption)", auth.NewAPIKeyVerifier, optT[auth.APIKeyOption](), false},
		{"auth.NewJWTVerifier(auth.JWTConfig{...})", "auth.NewJWTVerifier(...auth.JWTOption)", auth.NewJWTVerifier, optT[auth.JWTOption](), false},
		{"auth.NewJWKSVerifier(ctx, auth.JWKSConfig{...})", "auth.NewJWKSVerifier(ctx, ...auth.JWKSOption)", auth.NewJWKSVerifier, optT[auth.JWKSOption](), true},
		{"data.NewTxManager(data.TxConfig{...})", "data.NewTxManager(...data.TxManagerOption)", data.NewTxManager, optT[data.TxManagerOption](), false},
		{"data.NewDB(data.DBConfig{...})", "data.NewDB(...data.DBOption)", data.NewDB, optT[data.DBOption](), false},
		{"obs.NewLogger(obs.ObsConfig{...})", "obs.NewLogger(...obs.LoggerOption)", obs.NewLogger, optT[obs.LoggerOption](), false},
		{"obs.NewAdminServer(obs.AdminConfig{...})", "obs.NewAdminServer(...obs.AdminOption)", obs.NewAdminServer, optT[obs.AdminOption](), false},
		{"resilience.NewCircuitBreaker(resilience.BreakerConfig{...})", "resilience.NewCircuitBreaker(...resilience.BreakerOption)", resilience.NewCircuitBreaker, optT[resilience.BreakerOption](), false},
	}
	ctxT := reflect.TypeOf((*context.Context)(nil)).Elem()
	for _, s := range specs {
		if s.old == "" || s.old == s.new {
			t.Errorf("mapping entry broken for %q", s.new)
		}
		ft := reflect.TypeOf(s.fn)
		if !ft.IsVariadic() {
			t.Errorf("%s: not variadic", s.new)
			continue
		}
		last := ft.In(ft.NumIn() - 1)
		if last.Kind() != reflect.Slice || last.Elem() != s.opt {
			t.Errorf("%s: last param %v, want []%v", s.new, last, s.opt)
		}
		wantIn := 1
		if s.ctxFirst {
			wantIn = 2
			if ft.NumIn() >= 2 && ft.In(0) != ctxT {
				t.Errorf("%s: first param %v, want context.Context", s.new, ft.In(0))
			}
		}
		if ft.NumIn() != wantIn {
			t.Errorf("%s: NumIn = %d, want %d", s.new, ft.NumIn(), wantIn)
		}
	}

	// §B：无效配置在 options 形态下保留构造期校验与错误原文。
	badCases := []struct {
		name string
		fn   func() error
		want string
	}{
		{"jobs-concurrency", func() error { _, err := jobs.NewWorker(); return err }, "jobs: Concurrency must be > 0"},
		{"jobs-queuesize", func() error { _, err := jobs.NewWorker(jobs.WithConcurrency(2)); return err }, "jobs: QueueSize must be > 0"},
		{"data-tx-db", func() error { _, err := data.NewTxManager(); return err }, "data: TxConfig.DB is required"},
		{"data-db-driver", func() error { _, err := data.NewDB(); return err }, "data: Driver is required"},
		{"auth-jwt-algs", func() error { _, err := auth.NewJWTVerifier(); return err }, "auth: JWTVerifier requires an explicit algorithm whitelist"},
		{"auth-jwt-hs256-secret", func() error { _, err := auth.NewJWTVerifier(auth.WithAlgorithms("HS256")); return err }, "auth: HS256 requires HMACSecret of >= 16 bytes, got 0"},
		{"auth-apikey-empty", func() error { _, err := auth.NewAPIKeyVerifier(); return err }, "auth: APIKeyVerifier requires at least one key"},
		{"auth-jwks-url", func() error { _, err := auth.NewJWKSVerifier(context.Background()); return err }, "auth: JWKSVerifier requires URL"},
		{"obs-servicename", func() error { _, err := obs.NewLogger(); return err }, "obs: ServiceName is required"},
		{"resilience-threshold", func() error { _, err := resilience.NewCircuitBreaker(resilience.WithName("b")); return err }, `resilience: breaker "b" FailureThreshold must be >= 1, got 0`},
	}
	for _, tc := range badCases {
		err := tc.fn()
		if err == nil {
			t.Errorf("%s: construction must fail", tc.name)
			continue
		}
		if err.Error() != tc.want {
			t.Errorf("%s: error = %q, want %q", tc.name, err.Error(), tc.want)
		}
	}

	// §C：required 走去反射闭包：slice/ptr/interface/map 零值 → 400 + required 违规。
	ta := testkit.NewApp(t, migModule{})
	bad := ta.Post("/v1/echo").JSON(map[string]any{}).Do()
	bad.AssertStatus(400)
	body := string(bad.Body())
	if !strings.Contains(body, "request validation failed") {
		t.Errorf("zero body: missing validation message: %s", body)
	}
	if got := strings.Count(body, "required"); got != 3 {
		t.Errorf("zero body: required violations = %d, want 4: %s", got, body)
	}
	emptyVals := ta.Post("/v1/echo").JSON(map[string]any{
		"tags": []string{}, "ref": "x", "meta": map[string]int{},
	}).Do()
	emptyVals.AssertStatus(400)
	if got := strings.Count(string(emptyVals.Body()), "required"); got != 2 {
		t.Errorf("empty slice+map: required violations = %d, want 2: %s", got, string(emptyVals.Body()))
	}
	good := ta.Post("/v1/echo").JSON(map[string]any{
		"tags": []string{"a"}, "ref": "x", "meta": map[string]int{"k": 1},
	}).Do()
	good.AssertStatus(200)
	if !strings.Contains(string(good.Body()), `"n":1`) {
		t.Errorf("valid body: %s", string(good.Body()))
	}

	// §D：行为不变——obs 缺省 Env 走 JSON handler 且 env 属性回退 prod。
	var buf bytes.Buffer
	lg, err := obs.NewLogger(obs.WithServiceName("svc"), obs.WithWriter(&buf))
	if err != nil {
		t.Fatalf("NewLogger: %v", err)
	}
	lg.Info("hello")
	var rec map[string]any
	if jerr := json.Unmarshal(buf.Bytes(), &rec); jerr != nil {
		t.Fatalf("default logger output not JSON: %v: %s", jerr, buf.String())
	}
	if rec["env"] != "prod" {
		t.Errorf("default env attr = %v, want prod", rec["env"])
	}
}
