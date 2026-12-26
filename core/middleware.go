package core

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"sync"
	"time"
)

// Middleware 包装下一个处理器，提前响应时不调用 next。
type Middleware func(http.Handler) http.Handler

// chainMiddleware 由外到内组装中间件。
func chainMiddleware(h http.Handler, mws []Middleware) http.Handler {
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	return h
}

// RequestIDMiddleware 为每个请求注入 crypto/rand 生成的 RequestID，
// 并写回 X-Request-Id 响应头（docs/design/01 §6.2）。
func RequestIDMiddleware() Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id := newRequestID()
			w.Header().Set("X-Request-Id", id)
			next.ServeHTTP(w, r.WithContext(contextWithRequestID(r.Context(), id)))
		})
	}
}

// MaxBodyMiddleware 全局请求体大小限制（默认 1MB，安全基线）。
func MaxBodyMiddleware(limit int64) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Body != nil && limit > 0 {
				r.Body = http.MaxBytesReader(w, r.Body, limit)
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RecoverMiddleware 捕获业务 panic 转结构化 500；完整堆栈只进日志。
func RecoverMiddleware(log *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			defer func() {
				if rec := recover(); rec != nil {
					if rec == http.ErrAbortHandler {
						panic(rec) // 服务器内部协议，继续上抛
					}
					reqID := requestIDFromContext(r.Context())
					log.ErrorContext(r.Context(), "panic recovered",
						"request_id", reqID,
						"method", r.Method, "path", r.URL.Path,
						"panic", fmt.Sprintf("%v", rec),
						"stack", string(debug.Stack()),
					)
					if isCommitted(w) {
						return
					}
					writeError(w, r, NewError(KindInternal, "", "internal server error"),
						http.StatusInternalServerError, reqID, traceIDFromRequest(r), false, log)
				}
			}()
			next.ServeHTTP(w, r)
		})
	}
}

// isCommitted 检查响应头是否已提交（沿 Unwrap 链兼容外层包装器）。
func isCommitted(w http.ResponseWriter) bool {
	type committer interface{ Committed() bool }
	for {
		if c, ok := w.(committer); ok {
			return c.Committed()
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return false
		}
		w = u.Unwrap()
	}
}

// statusWriterPool 复用包裹器，访问日志热路径零额外分配。
var statusWriterPool = sync.Pool{New: func() any { return new(statusWriter) }}

// AccessLogMiddleware 记录结构化访问日志（Phase 1 最小集）。
// 热路径纪律：statusWriter 池化 + slog.LogAttrs（typed attrs 免接口装箱）。
func AccessLogMiddleware(log *slog.Logger) Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			sw := statusWriterPool.Get().(*statusWriter)
			sw.ResponseWriter = w
			sw.status = http.StatusOK
			sw.written = 0
			sw.committed = false
			defer func() {
				log.LogAttrs(r.Context(), slog.LevelInfo, "request",
					slog.String("request_id", requestIDFromContext(r.Context())),
					slog.String("method", r.Method),
					slog.String("path", r.URL.Path),
					slog.Int("status", sw.status),
					slog.Int("bytes", sw.written),
					slog.Int64("duration_ms", time.Since(start).Milliseconds()),
				)
				sw.ResponseWriter = nil
				statusWriterPool.Put(sw)
			}()
			next.ServeHTTP(sw, r)
		})
	}
}

// statusWriter 捕获状态码与字节数（供日志与半截响应检测）。
type statusWriter struct {
	http.ResponseWriter
	status    int
	written   int
	committed bool
}

// Unwrap 暴露底层 ResponseWriter，使 http.ResponseController 能穿透执行 Hijack 等。
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// FlushError 委托底层 ResponseWriter 执行 Flush，并在未提交时标记 200 已提交，
// 防止 Raw 流式端点 Flush 后 panic 被 RecoverMiddleware 覆盖写 500 JSON。
func (w *statusWriter) FlushError() error {
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if !errors.Is(err, http.ErrNotSupported) && !w.committed {
		w.status = http.StatusOK
		w.committed = true
	}
	return err
}

// Committed 报告最终响应头是否已写出（1xx 临时响应头不锁定）。
func (w *statusWriter) Committed() bool { return w.committed }

func (w *statusWriter) WriteHeader(code int) {
	if code >= 100 && code < 200 {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	if !w.committed {
		w.status = code
		w.committed = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if !w.committed {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(b)
	w.written += n
	return n, err
}

// responseBufferPool 池化响应缓冲；超过 64KB 的缓冲不归还（防驻留大对象）。
const maxPooledBuffer = 64 << 10

var responseBufferPool = sync.Pool{
	New: func() any { return new(bytes.Buffer) },
}

func getResponseBuffer() *bytes.Buffer {
	return responseBufferPool.Get().(*bytes.Buffer)
}

func putResponseBuffer(b *bytes.Buffer) {
	if b.Cap() > maxPooledBuffer {
		return // 大缓冲直接丢弃，防池膨胀
	}
	b.Reset()
	responseBufferPool.Put(b)
}

// writeError 统一错误写出：编码到 buffer、一次性 WriteHeader+Write。
// allowLog 由调用方决定（单次处理规则）：handler 阶段已记录的错误传 false。
// 5xx/403/429 记录 cause 链与堆栈级信息；其余级别只记安全字段。
func writeError(w http.ResponseWriter, r *http.Request, ge *Error, status int, reqID, traceID string, allowLog bool, log *slog.Logger) {
	body := errorEnvelope{Error: errorWire{
		Code:      ge.Code,
		Message:   ge.Message,
		Hint:      ge.Hint,
		Fields:    ge.Fields,
		RequestID: reqID,
		TraceID:   traceID,
	}}
	buf := getResponseBuffer()
	defer putResponseBuffer(buf)
	if err := json.NewEncoder(buf).Encode(body); err != nil {
		http.Error(w, `{"error":{"code":"INTERNAL_ERROR","message":"internal server error"}}`, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Method == http.MethodHead {
		// HEAD 响应只带头部；长度照常声明，禁止写体（RFC 9110 §9.3.2）。
		w.Header().Set("Content-Length", strconv.Itoa(buf.Len()))
		w.WriteHeader(status)
		return
	}
	w.WriteHeader(status)
	_, _ = w.Write(buf.Bytes())
	if !allowLog || log == nil {
		return
	}
	attrs := []any{
		"request_id", reqID, "method", r.Method, "path", r.URL.Path,
		"status", status, "code", ge.Code, "error", ge.Error(),
	}
	level := ge.Kind.logLevel()
	if status == 499 {
		level = slog.LevelInfo
	}
	if status >= 500 || level >= slog.LevelError {
		attrs = append(attrs, "cause_chain", fmt.Sprintf("%+v", ge.Cause))
	}
	log.Log(r.Context(), level, "request error", attrs...)
}
