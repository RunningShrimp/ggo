package testkit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/RunningShrimp/ggo/core"
)

// ResponseAssertion 对单次请求结果执行链式断言。
// 断言失败立即 t.Fatal；全部通过返回自身支持继续链式调用。
type ResponseAssertion struct {
	a      testingTB
	app    *core.App
	method string
	path   string
	status int
	body   []byte
	header http.Header
}

// testingTB 限定断言依赖的 testing.TB 能力子集（便于未来独立化）。
type testingTB interface {
	Fatalf(format string, args ...any)
	Errorf(format string, args ...any)
}

// Status 返回响应状态码。
func (r *ResponseAssertion) Status() int { return r.status }

// Body 返回原始响应体。
func (r *ResponseAssertion) Body() []byte { return r.body }

// Header 返回响应头。
func (r *ResponseAssertion) Header() http.Header { return r.header }

// AssertStatus 断言状态码；命中已注册端点时同步校验元数据 SuccessStatus 契约漂移。
func (r *ResponseAssertion) AssertStatus(code int) *ResponseAssertion {
	if r.status != code {
		r.a.Fatalf("AssertStatus %s %s: got %d want %d, body: %.512s",
			r.method, r.path, r.status, code, r.body)
		return r
	}
	// SuccessStatus 契约仅约束成功响应；错误响应（4xx/5xx）走 Errors(...) 清单校验。
	if r.app != nil && code >= 200 && code < 300 {
		if m, ok := r.matchEndpoint(); ok && m.SuccessStatus != 0 && m.SuccessStatus != code {
			r.a.Fatalf("AssertStatus contract drift: endpoint %s %s declares SuccessStatus %d but response was %d",
				m.Method, m.Pattern, m.SuccessStatus, code)
		}
	}
	return r
}

// AssertErrorCode 断言标准错误信封 {"error":{"code":...}} 的业务码，
// 并做契约漂移校验：该码必须出现在端点 Errors(...) 声明清单中
// （docs/design/03 §1.2）。未注册端点（404 等）跳过漂移校验。
func (r *ResponseAssertion) AssertErrorCode(code string) *ResponseAssertion {
	var wire struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(r.body, &wire); err != nil {
		r.a.Fatalf("AssertErrorCode %q on %s %s: body is not a valid error envelope: %v; body: %.512s",
			code, r.method, r.path, err, r.body)
		return r
	}
	if wire.Error.Code == "" {
		r.a.Fatalf("AssertErrorCode %q: envelope missing error.code; body: %.512s", code, r.body)
		return r
	}
	if wire.Error.Code != code {
		r.a.Fatalf("AssertErrorCode: got %q want %q; body: %.512s", wire.Error.Code, code, r.body)
		return r
	}
	if r.app != nil {
		if m, ok := r.matchEndpoint(); ok && len(m.DeclaredErrors) > 0 && !containsString(m.DeclaredErrors, code) {
			r.a.Fatalf("AssertErrorCode contract drift: endpoint %s %s does not declare error %q (declared: %v)",
				m.Method, m.Pattern, code, m.DeclaredErrors)
		}
	}
	return r
}

// AssertJSONPath 断言响应体中点分路径的值（如 "data.order.id"、"error.code"）。
// want 经 JSON 往返归一化后与实际值深度比较，兼容数值类型差异。
// 数组下标写作 data.items.0.id。
func (r *ResponseAssertion) AssertJSONPath(path string, want any) *ResponseAssertion {
	var doc any
	if err := json.Unmarshal(r.body, &doc); err != nil {
		r.a.Fatalf("AssertJSONPath %q: body is not valid JSON: %v; body: %.512s", path, err, r.body)
		return r
	}
	got, ok := lookupPath(doc, path)
	if !ok {
		r.a.Fatalf("AssertJSONPath %q: path not found in body: %.512s", path, r.body)
		return r
	}
	normWant, err := normalizeJSON(want)
	if err != nil {
		r.a.Fatalf("AssertJSONPath %q: want value not JSON-comparable: %v", path, err)
		return r
	}
	if !jsonEqual(got, normWant) {
		r.a.Fatalf("AssertJSONPath %q: got %#v want %#v", path, got, normWant)
	}
	return r
}

// Decode 将成功响应体解码到 target：
// 信封模式（{"data": ...}）自动解包 data 字段，裸响应直接解码；
// target 必须是指针。
func (r *ResponseAssertion) Decode(target any) *ResponseAssertion {
	var doc any
	if err := json.Unmarshal(r.body, &doc); err != nil {
		r.a.Fatalf("Decode: body is not valid JSON: %v; body: %.512s", err, r.body)
		return r
	}
	payload := doc
	if m, isMap := doc.(map[string]any); isMap {
		if data, has := m["data"]; has {
			payload = data
		}
	}
	b, err := json.Marshal(payload)
	if err != nil {
		r.a.Fatalf("Decode: re-encode payload: %v", err)
		return r
	}
	if err := json.NewDecoder(bytes.NewReader(b)).Decode(target); err != nil {
		r.a.Fatalf("Decode: %v; payload: %.512s", err, b)
	}
	return r
}

// AssertHeader 断言响应头取值。
func (r *ResponseAssertion) AssertHeader(key, want string) *ResponseAssertion {
	if got := r.header.Get(key); got != want {
		r.a.Fatalf("AssertHeader %q: got %q want %q", key, got, want)
	}
	return r
}

// matchEndpoint 按 method + 请求路径匹配已注册端点元数据（契约漂移检查用）。
func (r *ResponseAssertion) matchEndpoint() (core.EndpointMeta, bool) {
	if r.app == nil || r.method == "" {
		return core.EndpointMeta{}, false
	}
	for _, m := range r.app.Endpoints() {
		if m.Method == r.method && patternMatches(m.Pattern, r.path) {
			return m, true
		}
	}
	return core.EndpointMeta{}, false
}

// patternMatches 判断实际请求路径是否命中路由模板
// （模板段 {name} 匹配任意单段，{name...} 吞并剩余全部段，{$} 为精确收尾标记）。
func patternMatches(pattern, path string) bool {
	if i := strings.IndexByte(path, '?'); i >= 0 {
		path = path[:i]
	}
	ps := splitSegments(path)
	pt := splitSegments(pattern)
	// {$} 标记段不消耗路径段：从模板尾部剔除后要求路径不多不少。
	for len(pt) > 0 && pt[len(pt)-1] == "{$}" {
		pt = pt[:len(pt)-1]
	}
	pi := 0
	for i, seg := range pt {
		if strings.HasSuffix(seg, "...}") {
			return i < len(ps) // 通配段至少吞并一段
		}
		if pi >= len(ps) {
			return false
		}
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			pi++
			continue
		}
		if ps[pi] != seg {
			return false
		}
		pi++
	}
	return pi == len(ps)
}

// splitSegments 与 core 路由保持一致的段切分：去首尾斜杠后按 / 切分。
func splitSegments(s string) []string {
	s = strings.Trim(s, "/")
	if s == "" {
		return nil
	}
	return strings.Split(s, "/")
}

// lookupPath 在解码后的 JSON 文档中按点分路径取值。
func lookupPath(doc any, path string) (any, bool) {
	cur := doc
	for seg := range strings.SplitSeq(path, ".") {
		if m, ok := cur.(map[string]any); ok {
			cur, ok = m[seg]
			if !ok {
				return nil, false
			}
			continue
		}
		arr, ok := cur.([]any)
		if !ok {
			return nil, false
		}
		idx := 0
		for _, c := range []byte(seg) {
			if c < '0' || c > '9' {
				return nil, false
			}
			idx = idx*10 + int(c-'0')
		}
		if idx >= len(arr) {
			return nil, false
		}
		cur = arr[idx]
	}
	return cur, true
}

// normalizeJSON 把任意值经 JSON 往返转为可比对的通用结构。
func normalizeJSON(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// jsonEqual 比较两个已归一化 JSON 值。
func jsonEqual(a, b any) bool {
	ab, errA := json.Marshal(a)
	bb, errB := json.Marshal(b)
	if errA != nil || errB != nil {
		return false
	}
	return bytes.Equal(ab, bb)
}

func containsString(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// String 便于失败信息定位。
func (r *ResponseAssertion) String() string {
	return fmt.Sprintf("status=%d body=%.256s", r.status, r.body)
}
