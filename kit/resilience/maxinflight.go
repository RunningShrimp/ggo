// Package resilience 提供 gGo 应用的稳定性与过载保护中间件（docs/design/02 §3）。
//
// 设计铁律（docs/design/02 开篇）：有界资源（Limit Everything）、安全默认、
// 构造期 Fail-Fast —— 所有构造函数校验参数并返回 error；本包零包级可变全局
// 状态，每个实例自带互斥与计数。
//
// 仅依赖 core 与标准库。
package resilience

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/ggo-framework/ggo/core"
)

// ErrCircuitOpen 是熔断器处于 Open 态时的快速失败哨兵错误。
var ErrCircuitOpen = errors.New("resilience: circuit breaker is open")

// MaxInFlight 返回基于非阻塞有界信号量的并发上限中间件：超过上限的请求
// 立即得到 429 Too Many Requests（带 Retry-After 头），保护进程内存与下游
// 连接池不被排队拖死。limit 必须 >= 1。
func MaxInFlight(limit int, retryAfter time.Duration) (core.Middleware, error) {
	if limit < 1 {
		return nil, fmt.Errorf("resilience: MaxInFlight limit must be >= 1, got %d", limit)
	}
	if retryAfter < 0 {
		return nil, fmt.Errorf("resilience: MaxInFlight retryAfter must be >= 0, got %s", retryAfter)
	}
	if retryAfter == 0 {
		retryAfter = time.Second
	}
	sem := make(chan struct{}, limit)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
				next.ServeHTTP(w, r)
			default:
				w.Header().Set("Retry-After", strconv.Itoa(int(retryAfter.Seconds())))
				http.Error(w, "too many requests", http.StatusTooManyRequests)
			}
		})
	}, nil
}
