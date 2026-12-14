package core

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// HealthChecker 由 Module 可选实现；/readyz 并发探活（docs/design/02 §6）。
type HealthChecker interface {
	// Health 返回 nil 表示组件就绪；错误表示不就绪。
	Health(ctx context.Context) error
}

// Module 是 gGo 的功能装配单元：注册路由 + 可选生命周期钩子。
// 构造函数负责校验并返回 (*Module, error)；gGo 禁止 func init() 与全局状态。
type Module interface {
	// Name 返回模块唯一名（启动日志与诊断用）。
	Name() string
	// Routes 在启动期执行一次：向 Router 注册该模块端点。
	Routes(r *Router)
}

// Starter 模块可选实现：依赖就绪后的启动钩子。
type Starter interface {
	// OnStart 在监听器启动前调用；返回错误触发整体启动失败与逆序回滚。
	OnStart(ctx context.Context) error
}

// Stopper 模块可选实现：关停钩子（严格逆序调用）。
type Stopper interface {
	// OnStop 在流量排空后调用；错误经 errors.Join 汇总。
	OnStop(ctx context.Context) error
}

// healthStatus 是 /healthz 与 /readyz 的 JSON 形状。
type healthStatus struct {
	Status    string            `json:"status"`
	Ready     bool              `json:"ready"`
	Checks    map[string]string `json:"checks,omitempty"`
	RequestID string            `json:"request_id,omitempty"`
}

// mountSystemRoutes 挂载内置运维端点；不进入 Endpoints() 注册表（保持业务路由表干净）。
func (a *App) mountSystemRoutes() {
	a.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"status":"ok"}` + "\n"))
	})
	a.mux.HandleFunc("GET /readyz", a.handleReadyz)
	a.mux.HandleFunc("GET /docs", func(w http.ResponseWriter, r *http.Request) {
		writeJSONOK(w, map[string]any{"endpoints": a.Endpoints()})
	})
	a.mux.HandleFunc("GET /docs/openapi.json", func(w http.ResponseWriter, r *http.Request) {
		doc, err := openAPIDocument(a.endpoints, a.securitySchemes, a.serviceTitle, a.serviceVersion, a.addr)
		if err != nil {
			// fail-closed：无法如实描述安全语义时拒绝发布契约体（docs/roadmap-2027.md 决策 2-B）。
			a.logger.Error("openapi generation refused", "error", err.Error())
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error": map[string]any{
					"kind":    "internal",
					"code":    "DOCS_GENERATION_REFUSED",
					"message": err.Error(),
				},
			})
			return
		}
		writeJSONOK(w, doc)
	})
}

// handleReadyz 并发探测全部 HealthChecker；单探针 2s 超时；drain 中直接 503。
func (a *App) handleReadyz(w http.ResponseWriter, r *http.Request) {
	reqID := requestIDFromContext(r.Context())
	if !a.ready.Load() {
		writeHealth(w, healthStatus{Status: "draining", Ready: false, RequestID: reqID}, http.StatusServiceUnavailable)
		return
	}
	var checkers []struct {
		name string
		hc   HealthChecker
	}
	for _, m := range a.modules {
		if hc, ok := m.(HealthChecker); ok {
			checkers = append(checkers, struct {
				name string
				hc   HealthChecker
			}{m.Name(), hc})
		}
	}
	if len(checkers) == 0 {
		writeHealth(w, healthStatus{Status: "ok", Ready: true, RequestID: reqID}, http.StatusOK)
		return
	}
	results := make([]string, len(checkers))
	allReady := true
	var wg sync.WaitGroup
	for i, ck := range checkers {
		wg.Add(1)
		go func(i int, ck struct {
			name string
			hc   HealthChecker
		}) {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
			defer cancel()
			if err := ck.hc.Health(ctx); err != nil {
				results[i] = ck.name + ": " + err.Error()
				return
			}
			results[i] = ck.name + ": ok"
		}(i, ck)
	}
	wg.Wait()
	for _, res := range results {
		if res != "" && res[len(res)-3:] != " ok" {
			allReady = false
			break
		}
	}
	status := "ok"
	code := http.StatusOK
	if !allReady {
		status, code = "degraded", http.StatusServiceUnavailable
	}
	checks := map[string]string{}
	for _, res := range results {
		if res != "" {
			name, detail, _ := splitFirst(res, ": ")
			checks[name] = detail
		}
	}
	writeHealth(w, healthStatus{Status: status, Ready: allReady, Checks: checks, RequestID: reqID}, code)
}

func splitFirst(s, sep string) (string, string, bool) {
	head, rest, ok := cutStr(s, sep)
	return head, rest, ok
}

func cutStr(s, sep string) (string, string, bool) {
	for i := 0; i+len(sep) <= len(s); i++ {
		if s[i:i+len(sep)] == sep {
			return s[:i], s[i+len(sep):], true
		}
	}
	return s, "", false
}

func writeHealth(w http.ResponseWriter, body healthStatus, code int) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		// 头已写出；无法补救，保持静默（避免二次写头）。
		_ = fmt.Errorf("encode health body: %w", err)
	}
}

func writeJSONOK(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	_ = enc.Encode(v)
}
