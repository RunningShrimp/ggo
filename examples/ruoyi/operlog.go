package main

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"strings"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/kit/jobs"
)

// businessTypeFor 把 HTTP 方法映射为 RuoYi 操作类别（1新增 2修改 3删除）。
func businessTypeFor(method string) (int64, bool) {
	switch method {
	case http.MethodPost:
		return 1, true
	case http.MethodPut, http.MethodPatch:
		return 2, true
	case http.MethodDelete:
		return 3, true
	default:
		return 0, false
	}
}

// operActor holds the verified principal name populated post-auth for pre-auth operlog recording.
type operActor struct{ name string }

type operActorKey struct{}

// reqMeta captures request metadata (client IP, User-Agent) for typed handlers.
type reqMeta struct {
	remoteAddr string
	userAgent  string
}

type reqMetaKey struct{}

func reqMetaFromContext(ctx context.Context) reqMeta {
	m, _ := ctx.Value(reqMetaKey{}).(reqMeta)
	return m
}

func requestMetaMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), reqMetaKey{}, reqMeta{
			remoteAddr: r.RemoteAddr,
			userAgent:  r.UserAgent(),
		})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// operLogQueue 基于 kit/jobs Pool 的异步日志队列（背压有界，停机排空）。
type operLogQueue struct {
	pool *jobs.Pool
	db   *sql.DB
}

// newOperLogQueue 构造 Pool 并注册落库 handler。
func newOperLogQueue(db *sql.DB) (*operLogQueue, error) {
	p, err := jobs.NewPool(jobs.WithName("jobs.operlog"), jobs.WithConcurrency(2), jobs.WithQueueSize(256))
	if err != nil {
		return nil, err
	}
	q := &operLogQueue{pool: p, db: db}
	if err := p.Register("operlog", q.writeOne); err != nil {
		return nil, err
	}
	return q, nil
}

// EnqueueOperLog 投递一条操作日志（写入失败不影响主链路）。
func (q *operLogQueue) EnqueueOperLog(ctx context.Context, e OperLogR) {
	raw, err := json.Marshal(e)
	if err != nil {
		return
	}
	_ = q.pool.Enqueue(ctx, jobs.Job{Type: "operlog", Payload: raw})
}

// writeOne 单条落库（参数化写入；失败返回给队列记录/处理）。
func (q *operLogQueue) writeOne(ctx context.Context, job jobs.Job) error {
	var e OperLogR
	if err := json.Unmarshal(job.Payload, &e); err != nil {
		return fmt.Errorf("ruoyi: decode operlog job: %w", err)
	}
	_, err := q.db.ExecContext(ctx,
		`INSERT INTO sys_oper_log (title, business_type, request_method, oper_name, oper_url, oper_ip, status, oper_time)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		e.Title, e.BusinessType, e.RequestMethod, e.OperName, e.OperURL, e.OperIP, e.Status, e.OperTime)
	return err
}

// operLogPrincipalMiddleware records the verified principal name after authGate succeeds.
func operLogPrincipalMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if actor, ok := r.Context().Value(operActorKey{}).(*operActor); ok {
			if p, ok := contract.PrincipalFromContext(r.Context()); ok {
				if uname, ok := p.Claims["uname"].(string); ok && uname != "" {
					actor.name = uname
				} else {
					actor.name = p.Subject
				}
			}
		}
		next.ServeHTTP(w, r)
	})
}

// operLogMiddleware 复刻 RuoYi 的 @Log AOP：变更请求完成后异步落一条操作日志。
func operLogMiddleware(q *operLogQueue) httpx.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			bt, ok := businessTypeFor(r.Method)
			if !ok {
				next.ServeHTTP(w, r)
				return
			}
			actor := &operActor{}
			ctx := context.WithValue(r.Context(), operActorKey{}, actor)
			sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
			next.ServeHTTP(sw, r.WithContext(ctx))
			// 队列任务活得比请求久：解绑 request 取消信号（保留 trace 等值），否则响应返回后 ctx
			// 已取消、Enqueue 会静默丢任务。
			q.EnqueueOperLog(context.WithoutCancel(ctx), OperLogR{
				Title:         "ruoyi-system",
				BusinessType:  bt,
				RequestMethod: r.Method,
				OperName:      actor.name,
				OperURL:       r.URL.Path,
				OperIP:        remoteIP(r.RemoteAddr),
				Status:        statusFromCode(sw.code),
				OperTime:      nowSeconds(),
			})
		})
	}
}

// statusWriter 捕获响应码。
type statusWriter struct {
	http.ResponseWriter
	code int
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *statusWriter) WriteHeader(code int) {
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		w.ResponseWriter.WriteHeader(code)
		return
	}
	w.code = code
	w.ResponseWriter.WriteHeader(code)
}

func statusFromCode(code int) int64 {
	if code < 400 {
		return 0
	}
	return 1
}

func remoteIP(addr string) string {
	addr = strings.TrimSpace(addr)
	if host, _, err := net.SplitHostPort(addr); err == nil {
		return host
	}
	if ap, err := netip.ParseAddr(strings.Trim(addr, "[]")); err == nil {
		return ap.String()
	}
	return addr
}
