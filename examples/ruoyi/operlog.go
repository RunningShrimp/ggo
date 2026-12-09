package main

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/ggo-framework/ggo/core"
	"github.com/ggo-framework/ggo/kit/jobs"
)

// businessTypeMap 把 HTTP 方法映射为 RuoYi 操作类别（1新增 2修改 3删除）。
var businessTypeMap = map[string]int64{
	http.MethodPost:   1,
	http.MethodPut:    2,
	http.MethodPatch:  2,
	http.MethodDelete: 3,
}

// operLogQueue 基于 kit/jobs Worker 的异步日志队列（背压有界，停机排空）。
type operLogQueue struct {
	worker *jobs.Worker
	db     *sql.DB
}

// newOperLogQueue 构造 Worker 并注册落库 handler。
func newOperLogQueue(db *sql.DB) (*operLogQueue, error) {
	w, err := jobs.NewWorker(jobs.WorkerConfig{Concurrency: 2, QueueSize: 256})
	if err != nil {
		return nil, err
	}
	q := &operLogQueue{worker: w, db: db}
	if err := w.Register("operlog", q.writeOne); err != nil {
		return nil, err
	}
	return q, nil
}

// EnqueueOperLog 投递一条操作日志（写入失败不影响主链路）。
func (q *operLogQueue) EnqueueOperLog(ctx context.Context, e OperLogR) {
	_ = q.worker.Enqueue(ctx, jobs.Job{Type: "operlog", Payload: e})
}

// writeOne 单条落库（参数化写入；失败仅记队列错误）。
func (q *operLogQueue) writeOne(ctx context.Context, job jobs.Job) error {
	e, ok := job.Payload.(OperLogR)
	if !ok {
		return nil
	}
	_, err := q.db.ExecContext(ctx,
		`INSERT INTO sys_oper_log (title, business_type, request_method, oper_name, oper_url, oper_ip, status, oper_time)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		e.Title, e.BusinessType, e.RequestMethod, e.OperName, e.OperURL, e.OperIP, e.Status, e.OperTime)
	return err
}

// operLogMiddleware 复刻 RuoYi 的 @Log AOP：变更请求完成后异步落一条操作日志。
func operLogMiddleware(q *operLogQueue) core.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			bt, ok := businessTypeMap[r.Method]
			if !ok {
				next.ServeHTTP(w, r)
				return
			}
			sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
			next.ServeHTTP(sw, r)
			q.EnqueueOperLog(r.Context(), OperLogR{
				Title:         "ruoyi-system",
				BusinessType:  bt,
				RequestMethod: r.Method,
				OperName:      subjectFromAuth(r.Header.Get("Authorization")),
				OperURL:       r.URL.Path,
				OperIP:        remoteIP(r),
				Status:        statusFromCode(sw.code),
				OperTime:      nowSeconds(),
			})
		})
	}
}

// statusWriter 捕获响应码（与 core AccessLog 同法）。
type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) WriteHeader(code int) {
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

func statusFromCode(code int) int64 {
	if code < 400 {
		return 0
	}
	return 1
}

func remoteIP(r *http.Request) string {
	host := r.RemoteAddr
	if i := strings.LastIndex(host, ":"); i > 0 {
		host = host[:i]
	}
	return host
}

// subjectFromAuth 从 Bearer JWT 解出登录名（仅用于日志展示，不做签名校验）。
func subjectFromAuth(header string) string {
	token, ok := strings.CutPrefix(header, "Bearer ")
	if !ok {
		return ""
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Uname string `json:"uname"`
	}
	if json.Unmarshal(raw, &claims) != nil {
		return ""
	}
	return claims.Uname
}
