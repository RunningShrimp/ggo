package obs

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Span 携带 W3C trace 标识与计时（docs/design/02 §2.3）。
type Span struct {
	TraceID string // 32 hex
	SpanID  string // 16 hex
	Parent  string
	Name    string
	start   time.Time
	Status  string // "" | "error"
}

type spanCtxKey struct{}
type requestIDKey struct{}

// requestIDFrom 读显式注入的 request id（admin/后台任务用）。
func requestIDFrom(ctx context.Context) string {
	v, _ := ctx.Value(requestIDKey{}).(string)
	return v
}

func spanFromContext(ctx context.Context) *Span {
	v, _ := ctx.Value(spanCtxKey{}).(*Span)
	return v
}

// SpanFromContext 暴露当前 Span（导出供自定义中间件读取）。
func SpanFromContext(ctx context.Context) *Span {
	return spanFromContext(ctx)
}

// parseTraceparent 解析并校验 W3C traceparent（版本 00-ff、trace id 32 hex、
// span id 16 hex、flags 2 hex）。
func parseTraceparent(raw string) (traceID, spanID string, ok bool) {
	parts := strings.Split(strings.TrimSpace(raw), "-")
	if len(parts) != 4 {
		return "", "", false
	}
	if parts[0] != "00" && !isHex(parts[0], 2) {
		return "", "", false
	}
	if !isHex(parts[1], 32) || !isHex(parts[2], 16) || !isHex(parts[3], 2) {
		return "", "", false
	}
	if allZero(parts[1]) || allZero(parts[2]) {
		return "", "", false
	}
	return parts[1], parts[2], true
}

func isHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for _, c := range s {
		if !strings.ContainsRune("0123456789abcdefABCDEF", c) {
			return false
		}
	}
	return true
}

func allZero(s string) bool {
	return strings.Trim(s, "0") == ""
}

func newHexID(n int) string {
	b := make([]byte, n/2)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand 失败仅在系统熵枯竭时发生
		panic(fmt.Sprintf("obs: rand read: %v", err))
	}
	return hex.EncodeToString(b)
}

// TraceMiddleware 解析上游 traceparent（无则生成），创建请求级 Span，
// 回写响应 traceparent 并把 span 注入 ctx（docs/design/02 §2.3）。
func TraceMiddleware() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			traceID, parentID, ok := parseTraceparent(r.Header.Get("traceparent"))
			if !ok {
				traceID, parentID = newHexID(32), ""
			}
			span := &Span{TraceID: traceID, SpanID: newHexID(16), Parent: parentID, Name: r.Method + " " + r.URL.Path, start: time.Now()}
			if parentID == "" {
				span.Parent = ""
			}
			r = r.WithContext(context.WithValue(context.WithValue(r.Context(), spanCtxKey{}, span), requestIDKey{}, traceID[:16]))
			w.Header().Set("traceparent", fmt.Sprintf("00-%s-%s-01", span.TraceID, span.SpanID))
			next.ServeHTTP(w, r)
		})
	}
}

// StartSpan 在当前 ctx 之下创建子 Span（业务外呼用）。
func StartSpan(ctx context.Context, name string) (context.Context, *Span) {
	parent := spanFromContext(ctx)
	traceID := newHexID(32)
	if parent != nil {
		traceID = parent.TraceID
	}
	span := &Span{TraceID: traceID, SpanID: newHexID(16), Name: name, start: time.Now()}
	if parent != nil {
		span.Parent = parent.SpanID
	}
	return context.WithValue(ctx, spanCtxKey{}, span), span
}

// EndSpan 结束计时并标记错误状态；调用方负责经 Logger 记录。
func (s *Span) End(err error) {
	if err != nil {
		s.Status = "error"
	}
}

// Elapsed 返回 Span 已持续时长。
func (s *Span) Elapsed() time.Duration {
	return time.Since(s.start)
}
