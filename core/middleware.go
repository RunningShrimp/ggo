package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strconv"
	"sync"
	"time"
)

// Middleware 包装下一个处理器；返回 false 表示响应已写、终止链。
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
				// 已知长度且不超限的请求体跳过包装：server 按声明长度截断读取，
				// 超限不可能发生；未知长度（chunked）或声明超限才需要运行期强制。
				if r.ContentLength < 0 || r.ContentLength > limit {
					r.Body = http.MaxBytesReader(w, r.Body, limit)
				}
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
					writeError(w, r, NewError(KindInternal, "", "internal server error"),
						http.StatusInternalServerError, reqID, traceIDFromRequest(r), false, log)
				}
			}()
			next.ServeHTTP(w, r)
		})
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
			next.ServeHTTP(sw, r)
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

func (w *statusWriter) WriteHeader(code int) {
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

// bufferWriter 先编码到池化 buffer 再落盘，杜绝半截响应（docs/design/01 §2 步骤 10）。
type bufferWriter struct {
	w      http.ResponseWriter
	buf    *bytes.Buffer
	status int
}

func (bw *bufferWriter) Header() http.Header { return bw.w.Header() }

func (bw *bufferWriter) WriteHeader(code int) { bw.status = code }

func (bw *bufferWriter) Write(p []byte) (int, error) { return bw.buf.Write(p) }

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

// encodeJSONValue 把响应值编码为 JSON（用于 buffer 后整体写出）。
func encodeJSONValue(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return b, nil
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
	if status >= 500 || ge.Kind.logLevel() >= slog.LevelError {
		attrs = append(attrs, "cause_chain", fmt.Sprintf("%+v", ge.Cause))
	}
	log.Log(r.Context(), ge.Kind.logLevel(), "request error", attrs...)
}
