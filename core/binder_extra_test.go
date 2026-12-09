package core

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"
)

// ---- 全类型绑定矩阵 ----

type allBindReq struct {
	ID    uint32        `bind:"path:id" validate:"required"`
	Rate  float64       `bind:"query:rate" validate:"gt=0"`
	TTL   time.Duration `bind:"query:ttl"`
	Tags  []string      `bind:"query:tags"`
	Flag  bool          `bind:"query:flag"`
	When  time.Time     `bind:"header:X-When"`
	Limit int           `bind:"default=10" validate:"min=1,max=100"`
	Name  string        `bind:"query:name" validate:"oneof=a|b"`
}

type allBindResp struct {
	ID   uint32        `json:"id"`
	Rate float64       `json:"rate"`
	TTL  time.Duration `json:"ttl"`
	Tags []string      `json:"tags"`
	Flag bool          `json:"flag"`
	When string        `json:"when"`
	Lim  int           `json:"limit"`
	Name string        `json:"name"`
}

func TestBindMatrixAllSources(t *testing.T) {
	a, r := testApp(t)
	Get(r, "/m/{id}", func(c *Context, q *allBindReq) (*allBindResp, error) {
		return &allBindResp{q.ID, q.Rate, q.TTL, q.Tags, q.Flag,
			q.When.Format(time.RFC3339), q.Limit, q.Name}, nil
	}, Public())
	h := a.Handler()

	rec := doReq(t, h, http.MethodGet,
		"/m/7?rate=2.5&ttl=1h30m&tags=x&tags=y&flag=true&name=b", nil,
		map[string]string{"X-When": "2026-01-02T03:04:05Z"})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{`"id":7`, `"rate":2.5`, `"ttl":5400000000000`,
		`"tags":["x","y"]`, `"flag":true`, `"when":"2026-01-02T03:04:05Z"`, `"limit":10`, `"name":"b"`} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %s in %s", want, body)
		}
	}
}

func TestBindMatrixParseFailures(t *testing.T) {
	a, r := testApp(t)
	Get(r, "/m/{id}", func(c *Context, q *allBindReq) (*allBindResp, error) {
		return &allBindResp{}, nil
	}, Public())
	rec := doReq(t, a.Handler(), http.MethodGet,
		"/m/x?rate=abc&ttl=zz&flag=maybe", nil,
		map[string]string{"X-When": "not-a-time"})
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	fields := errBody(t, rec)["fields"].([]any)
	rules := map[string]string{}
	for _, f := range fields {
		fv := f.(map[string]any)
		if fv["rule"] == "parse" {
			rules[fv["field"].(string)] = "parse"
		}
	}
	for _, name := range []string{"id", "rate", "ttl", "flag", "X-When"} {
		if rules[name] != "parse" {
			t.Errorf("field %s missing parse violation, got %v", name, rules)
		}
	}
}

// ---- 校验规则矩阵 ----

type rulesReq struct {
	Opt   string   `bind:"query:opt" validate:"oneof=red|green"`
	Token string   `bind:"query:token" validate:"uuid"`
	Mail  string   `bind:"query:mail" validate:"email"`
	Home  string   `bind:"query:home" validate:"url"`
	Since string   `bind:"query:since" validate:"datetime"`
	S     string   `bind:"query:s" validate:"min=2,max=4"`
	Arr   []string `bind:"query:arr" validate:"max=2"`
	Num   int      `bind:"query:num" validate:"gte=10,lte=20"`
	Exact int      `bind:"query:exact" validate:"lt=5"`
}

func TestValidationRulesMatrix(t *testing.T) {
	a, r := testApp(t)
	Get(r, "/rules", func(c *Context, q *rulesReq) (*Empty, error) { return nil, nil }, Public())
	h := a.Handler()

	// 合法请求（全部通过）。
	rec := doReq(t, h, http.MethodGet,
		"/rules?opt=red&token=550e8400-e29b-41d4-a716-446655440000&mail=a@b.co&home=https://x.dev&p&since=2026-01-02T03:04:05Z&s=abc&arr=1&num=15&exact=3", nil, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("valid case: status = %d body=%s", rec.Code, rec.Body.String())
	}

	// 逐项非法请求：规则名必须精确匹配。
	cases := []struct {
		query string
		field string
		rule  string
	}{
		{"opt=blue", "opt", "oneof"},
		{"token=nope", "token", "uuid"},
		{"mail=nope", "mail", "email"},
		{"home=ftp:://x", "home", "url"},
		{"since=yesterday", "since", "datetime"},
		{"s=a", "s", "min"},
		{"s=abcde", "s", "max"},
		{"arr=1&arr=2&arr=3", "arr", "max"},
		{"num=5", "num", "gte"},
		{"num=25", "num", "lte"},
		{"exact=5", "exact", "lt"},
	}
	for _, tc := range cases {
		rec := doReq(t, h, http.MethodGet, "/rules?"+tc.query, nil, nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d body=%s", tc.query, rec.Code, rec.Body.String())
			continue
		}
		fields := errBody(t, rec)["fields"].([]any)
		fv := fields[0].(map[string]any)
		if fv["field"] != tc.field || fv["rule"] != tc.rule {
			t.Errorf("%s: got %v/%v want %s/%s", tc.query, fv["field"], fv["rule"], tc.field, tc.rule)
		}
	}
}

// ---- JSON 解码分支 ----

func TestDecodeJSONInvalidAndTrailing(t *testing.T) {
	a, r := testApp(t)
	Post(r, "/o", func(c *Context, q *createOrderReq) (*createOrderResp, error) {
		return &createOrderResp{}, nil
	}, Public())
	h := a.Handler()
	for name, body := range map[string]string{
		"invalid":  `{oops`,
		"trailing": `{"sku":"ABC","qty":1} tail`,
		"unknown":  `{"sku":"ABC","qty":1,"x":1}`,
	} {
		rec := doReq(t, h, http.MethodPost, "/o", []byte(body), nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d body=%s", name, rec.Code, rec.Body.String())
		}
	}
}

// ---- ValidateWithContext 与签名检查 ----

type ctxValReq struct {
	X string `json:"x"`
}

func (v *ctxValReq) ValidateWithContext(ctx context.Context) error {
	switch v.X {
	case "bad":
		return Invalidf("x is bad").WithViolations(FieldViolation{Field: "x", Rule: "custom", Message: "nope"})
	case "boom":
		return errors.New("plain failure")
	}
	return nil
}

func TestValidateWithContextPaths(t *testing.T) {
	a, r := testApp(t)
	Post(r, "/cv", func(c *Context, q *ctxValReq) (*Empty, error) { return nil, nil }, Public())
	h := a.Handler()

	rec := doReq(t, h, http.MethodPost, "/cv", []byte(`{"x":"bad"}`), nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("bad: status = %d", rec.Code)
	}
	fv := errBody(t, rec)["fields"].([]any)[0].(map[string]any)
	if fv["field"] != "x" || fv["rule"] != "custom" {
		t.Fatalf("violation = %v", fv)
	}

	rec = doReq(t, h, http.MethodPost, "/cv", []byte(`{"x":"boom"}`), nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("boom: status = %d", rec.Code)
	}
	fv = errBody(t, rec)["fields"].([]any)[0].(map[string]any)
	if fv["rule"] != "validate" {
		t.Fatalf("generic rule = %v", fv)
	}

	if rec.Code = func() int { return doReq(t, h, http.MethodPost, "/cv", []byte(`{"x":"ok"}`), nil).Code }(); rec.Code != http.StatusNoContent {
		t.Fatalf("ok: status = %d", rec.Code)
	}
}

type sigNoArg struct{}

func (sigNoArg) Validate() error { return nil }

type sigWithCtx struct{}

func (sigWithCtx) Validate(ctx context.Context) error { return nil }

type sigExtraArg struct{}

func (sigExtraArg) Validate(ctx context.Context, n int) error { return nil }

type sigNoErr struct{}

func (sigNoErr) Validate() {}

func TestIsValidSig(t *testing.T) {
	// 真实方法类型：指针接收者的 Method Type 第 0 位是接收者。
	if m, ok := reflect.TypeOf(&sigNoArg{}).MethodByName("Validate"); !ok || !isValidSig(m.Type, false) {
		t.Fatal("Validate() error must be valid")
	}
	if m, ok := reflect.TypeOf(&sigWithCtx{}).MethodByName("Validate"); !ok || !isValidSig(m.Type, true) {
		t.Fatal("Validate(ctx) error must be valid")
	}
	if m, ok := reflect.TypeOf(&sigWithCtx{}).MethodByName("Validate"); !ok || isValidSig(m.Type, false) {
		t.Fatal("ctx method must not pass the no-ctx check")
	}
	if m, ok := reflect.TypeOf(&sigExtraArg{}).MethodByName("Validate"); !ok || isValidSig(m.Type, true) {
		t.Fatal("extra args must be rejected")
	}
	if m, ok := reflect.TypeOf(&sigNoErr{}).MethodByName("Validate"); !ok || isValidSig(m.Type, false) {
		t.Fatal("missing error return must be rejected")
	}
}

// ---- compileBindPlan 启动期校验分支 ----

func TestCompileBindPlanErrors(t *testing.T) {
	type badPathName struct {
		X int `bind:"path:"`
	}
	type badQueryName struct {
		X int `bind:"query:"`
	}
	type badHeaderName struct {
		X int `bind:"header:"`
	}
	type badDefault struct {
		X int `bind:"default="`
	}
	type badSource struct {
		X int `bind:"weird"`
	}
	type pathMissing struct {
		X int `bind:"path:id"`
	}
	type badBindType struct {
		X map[string]string `bind:"query:m"`
	}
	type badSliceElem struct {
		X []int `bind:"query:n"`
	}
	cases := []struct {
		probe   any
		pattern string
		substr  string
	}{
		{badPathName{}, "/x/{a}", "empty path name"},
		{badQueryName{}, "/x", "empty query name"},
		{badHeaderName{}, "/x", "empty header name"},
		{badDefault{}, "/x", "empty default value"},
		{badSource{}, "/x", "unknown bind source"},
		{pathMissing{}, "/x/{other}", `not present in pattern`},
		{badBindType{}, "/x", "unsupported bind type"},
		{badSliceElem{}, "/x", "only support []string"},
	}
	for _, tc := range cases {
		_, err := compileBindPlan(reflect.TypeOf(tc.probe), tc.pattern)
		if err == nil || !strings.Contains(err.Error(), tc.substr) {
			t.Errorf("%T: err = %v want contains %q", tc.probe, err, tc.substr)
		}
	}
	// 非 struct 请求类型直接拒绝。
	if _, err := compileBindPlan(reflect.TypeFor[string](), "/x"); err == nil ||
		!strings.Contains(err.Error(), "must be a struct") {
		t.Fatalf("string req err = %v", err)
	}
	// 嵌套 struct 扁平化：导出的嵌套字段照常绑定（偏移累加）。
	type NestedInner struct {
		Ver string `bind:"query:ver"`
	}
	type nestedOuter struct {
		NestedInner
		ID int64 `bind:"path:id"`
	}
	plan, err := compileBindPlan(reflect.TypeFor[nestedOuter](), "/o/{id}")
	if err != nil {
		t.Fatalf("nested plan: %v", err)
	}
	if len(plan.steps) != 2 {
		t.Fatalf("steps = %d want 2", len(plan.steps))
	}
}

// --- bind tag 逗号选项与 default 回填（query:status,default=all）---

func TestBindTagWithOptionsAndDefaults(t *testing.T) {
	t.Parallel()

	// parseBindSource：选项解析矩阵。
	t.Run("parse", func(t *testing.T) {
		t.Parallel()
		cases := []struct {
			tag            string
			wantSrc        bindSource
			wantName       string
			wantDef        string
			wantHasDef     bool
			wantParseError bool
		}{
			{tag: "query:status,default=all", wantSrc: srcQuery, wantName: "status", wantDef: "all", wantHasDef: true},
			{tag: "query:page", wantSrc: srcQuery, wantName: "page"},
			{tag: "path:id,required", wantSrc: srcPath, wantName: "id", wantParseError: true},
			{tag: "header:X-Request-Id,default=none", wantSrc: srcHeader, wantName: "X-Request-Id", wantDef: "none", wantHasDef: true},
			{tag: "query:status,default=", wantParseError: true},
			{tag: "query:status,bogus=1", wantParseError: true},
			{tag: "query:,default=all", wantParseError: true},
			{tag: "query:page,", wantSrc: srcQuery, wantName: "page"},
			{tag: "default=fallback", wantSrc: srcDefault, wantDef: "fallback", wantHasDef: true},
		}
		for _, tc := range cases {
			src, name, def, hasDef, err := parseBindSource(tc.tag)
			if tc.wantParseError {
				if err == nil {
					t.Errorf("parseBindSource(%q): want error, got src=%v name=%q", tc.tag, src, name)
				}
				continue
			}
			if err != nil {
				t.Fatalf("parseBindSource(%q): %v", tc.tag, err)
			}
			if src != tc.wantSrc || name != tc.wantName || def != tc.wantDef || hasDef != tc.wantHasDef {
				t.Errorf("parseBindSource(%q) = (%v,%q,%q,%v), want (%v,%q,%q,%v)",
					tc.tag, src, name, def, hasDef, tc.wantSrc, tc.wantName, tc.wantDef, tc.wantHasDef)
			}
		}
	})

	// 端到端：query 缺省回填 default，缺省值参与 oneof 裁决；显式传值覆盖默认。
	t.Run("endpoint-default", func(t *testing.T) {
		t.Parallel()
		type reqT struct {
			Status string `bind:"query:status,default=all" validate:"oneof=all|pending|paid"`
		}
		type respT struct {
			Status string `json:"status"`
		}
		newApp := func(t *testing.T) http.Handler {
			t.Helper()
			a, r := testApp(t)
			Get(r, "/echo", func(c *Context, req *reqT) (*respT, error) {
				return &respT{Status: req.Status}, nil
			}, Public())
			return a.Handler()
		}

		// 缺省 → default=all。
		rec := doReq(t, newApp(t), http.MethodGet, "/echo", nil, nil)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"all"`) {
			t.Fatalf("default query: status %d body %s", rec.Code, rec.Body.String())
		}

		// 显式合法值覆盖默认。
		rec2 := doReq(t, newApp(t), http.MethodGet, "/echo?status=paid", nil, nil)
		if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), `"status":"paid"`) {
			t.Fatalf("explicit query: status %d body %s", rec2.Code, rec2.Body.String())
		}

		// 显式非法值仍被 oneof 拒绝。
		rec3 := doReq(t, newApp(t), http.MethodGet, "/echo?status=bogus", nil, nil)
		if rec3.Code != http.StatusBadRequest {
			t.Fatalf("invalid query: status %d body %s", rec3.Code, rec3.Body.String())
		}
	})
}

// ---- 匿名嵌入结构体的绑定与校验 ----
// 回归：walkFields 曾用 f.IsExported() 跳过小写类型名的匿名嵌入字段
// （嵌入字段名=类型名 pageReq，未导出），导致 pageNum/pageSize 永远为零值。

type embeddedPage struct {
	PageNum  int64 `bind:"query:pageNum,default=1" validate:"min=1"`
	PageSize int64 `bind:"query:pageSize,default=10" validate:"min=1,max=100"`
}

type embeddedPageReq struct {
	embeddedPage
	Keyword string `bind:"query:keyword"`
}

type pagingResp struct {
	Page int64 `json:"page"`
	Size int64 `json:"size"`
}

func TestBindEmbeddedAnonymousStruct(t *testing.T) {
	a, r := testApp(t)
	Get(r, "/e", func(c *Context, q *embeddedPageReq) (*pagingResp, error) {
		return &pagingResp{Page: q.PageNum, Size: q.PageSize}, nil
	}, Public())
	h := a.Handler()

	// 显式 query 参数 → 嵌入字段被绑定。
	rec := doReq(t, h, http.MethodGet, "/e?pageNum=3&pageSize=25", nil, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"page":3`) ||
		!strings.Contains(rec.Body.String(), `"size":25`) {
		t.Fatalf("explicit paging: status=%d body=%s", rec.Code, rec.Body.String())
	}

	// 缺省 → default=1 / default=10 回填，且 min=1 校验不误报。
	rec = doReq(t, h, http.MethodGet, "/e", nil, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"page":1`) ||
		!strings.Contains(rec.Body.String(), `"size":10`) {
		t.Fatalf("default paging: status=%d body=%s", rec.Code, rec.Body.String())
	}
}
