package obs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"os"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core"
)

// AdminConfig 是管理面构造配置（docs/design/02 §2.3：仅绑内网回环/Pod IP，
// pprof 默认关闭，仅 GGO_PPROF_ENABLED=true 时挂载）。
type AdminConfig struct {
	// Addr 缺省 127.0.0.1:9091。
	Addr string
	// Checkers 参与 /readyz 并发探测。
	Checkers map[string]core.HealthChecker
	// Registry 供 /metrics 抓取；nil 则端点 404。
	Registry *Registry
	// Logger 记录管理面启动/探针失败；nil 用 slog.Default()。
	Logger *slog.Logger
	// PprofEnabled 显式开关；缺省读环境变量 GGO_PPROF_ENABLED。
	PprofEnabled *bool
}

// AdminServer 是独立管理端口（healthz/readyz/metrics/pprof）。
type AdminServer struct {
	cfg    AdminServerConfig
	srv    *http.Server
	logger *slog.Logger
}

// AdminServerConfig 是 AdminServer 运行期快照（内部）。
type AdminServerConfig = AdminConfig

// NewAdminServer 构造期校验地址并装配路由（不监听）。
func NewAdminServer(opts ...AdminOption) (*AdminServer, error) {
	var cfg AdminConfig
	for _, o := range opts {
		o(&cfg)
	}
	addr := cfg.Addr
	if addr == "" {
		addr = "127.0.0.1:9091"
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return nil, fmt.Errorf("obs: invalid admin addr %q: %w", addr, err)
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("/readyz", readyzHandler(cfg.Checkers, logger))
	if cfg.Registry != nil {
		reg := cfg.Registry
		mux.HandleFunc("/metrics", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
			_, _ = w.Write([]byte(reg.RenderMetrics()))
		})
	}
	enabled := pprofEnabled(cfg.PprofEnabled)
	if enabled {
		mux.HandleFunc("/debug/pprof/", pprof.Index)
		mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
		mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
		mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
		mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	}
	return &AdminServer{
		cfg:    cfg,
		logger: logger,
		srv: &http.Server{
			Addr:              addr,
			Handler:           mux,
			ReadHeaderTimeout: 5 * time.Second,
			ReadTimeout:       15 * time.Second,
			WriteTimeout:      35 * time.Second,
			IdleTimeout:       60 * time.Second,
			MaxHeaderBytes:    1 << 20,
		},
	}, nil
}

func pprofEnabled(explicit *bool) bool {
	if explicit != nil {
		return *explicit
	}
	return strings.EqualFold(os.Getenv("GGO_PPROF_ENABLED"), "true")
}

// probeTimeout 是单探针强制超时上限（docs/design/02 §2.3）。
const probeTimeout = 2 * time.Second

// readyzHandler 并发探测全部 HealthChecker，单探针 2s 上限；任一失败 503。
func readyzHandler(checkers map[string]core.HealthChecker, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		names := make([]string, 0, len(checkers))
		for n := range checkers {
			names = append(names, n)
		}
		sort.Strings(names)

		type result struct {
			name string
			err  error
		}
		results := make(chan result, len(names))
		var wg sync.WaitGroup
		for _, n := range names {
			wg.Add(1)
			go func(name string) {
				defer wg.Done()
				ctx, cancel := context.WithTimeout(r.Context(), probeTimeout)
				defer cancel()
				defer func() {
					if rec := recover(); rec != nil {
						logger.ErrorContext(r.Context(), "readyz probe panicked",
							slog.String("module", name),
							slog.Any("panic", rec),
							slog.String("stack", string(debug.Stack())),
						)
						results <- result{name, errors.New("probe panicked")}
					}
				}()
				done := make(chan error, 1)
				go func() {
					defer func() {
						if rec := recover(); rec != nil {
							logger.ErrorContext(context.WithoutCancel(r.Context()), "readyz probe panicked",
								slog.String("module", name),
								slog.Any("panic", rec),
								slog.String("stack", string(debug.Stack())),
							)
							done <- errors.New("probe panicked")
						}
					}()
					done <- checkers[name].Health(ctx)
				}()
				select {
				case err := <-done:
					results <- result{name, err}
				case <-ctx.Done():
					results <- result{name, fmt.Errorf("probe timeout after %s", probeTimeout)}
				}
			}(n)
		}
		wg.Wait()
		close(results)

		var failed []string
		var lines []string
		for res := range results {
			if res.err == nil {
				lines = append(lines, "[+] "+res.name)
				continue
			}
			failed = append(failed, res.name)
			lines = append(lines, "[-] "+res.name+": "+res.err.Error())
			logger.WarnContext(r.Context(), "readyz probe failed", slog.String("module", res.name), slog.String("error", res.err.Error()))
		}
		sort.Strings(lines)
		if len(failed) > 0 {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprintf(w, "readyz failed: %s\n%s\n", strings.Join(failed, ","), strings.Join(lines, "\n"))
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		_, _ = fmt.Fprintln(w, strings.Join(lines, "\n"))
	}
}

// ListenAndServe 启动管理面（阻塞；用 go AdminServer.ListenAndServe() 后台运行）。
func (a *AdminServer) ListenAndServe() error {
	err := a.srv.ListenAndServe()
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Serve 在给定监听器上启动管理面（与 ListenAndServe 对称，便于部署方或测试注入端口）。
func (a *AdminServer) Serve(l net.Listener) error {
	err := a.srv.Serve(l)
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// Shutdown 优雅停止（超时由 ctx 控制）。
func (a *AdminServer) Shutdown(ctx context.Context) error {
	return a.srv.Shutdown(ctx)
}

// HTTPMetricsConfig 是请求指标中间件配置（docs/design/02 §2.2 指标表）。
type HTTPMetricsConfig struct {
	// Registry 必填。
	Registry *Registry
	// Route 从请求提取路由模板（低基数）；nil 时全部记为 "UNMATCHED"。
	Route func(*http.Request) string
}

// HTTPMetricsMiddleware 记录 ggo_http_requests_total / duration / inflight；
// route 标签使用路由模板（低基数），未匹配路由为 "UNMATCHED"。
func HTTPMetricsMiddleware(cfg HTTPMetricsConfig) (func(http.Handler) http.Handler, error) {
	if cfg.Registry == nil {
		return nil, fmt.Errorf("obs: HTTPMetricsMiddleware requires Registry")
	}
	requests := cfg.Registry.Counter("ggo_http_requests_total", "HTTP requests.", "method", "route", "status_class")
	duration := cfg.Registry.Histogram("ggo_http_request_duration_seconds", "HTTP request duration.", nil, "method", "route")
	inflight := cfg.Registry.Gauge("ggo_http_inflight_requests", "In-flight HTTP requests.", "route")
	mw := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			route := "UNMATCHED"
			if cfg.Route != nil {
				if v := cfg.Route(r); v != "" {
					route = v
				}
			}
			start := time.Now()
			inflight.Add(1, route)
			defer inflight.Add(-1, route)
			sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
			next.ServeHTTP(sw, r)
			elapsed := time.Since(start).Seconds()
			class := statusClass(sw.status)
			method := normalizeMethod(r.Method)
			requests.Inc(method, route, class)
			duration.Observe(elapsed, method, route)
		})
	}
	return mw, nil
}

// statusWriter 捕获响应码。
type statusWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (s *statusWriter) WriteHeader(code int) {
	if !s.wroteHeader {
		s.status = code
		s.wroteHeader = true
	}
	s.ResponseWriter.WriteHeader(code)
}

// Unwrap 暴露底层 ResponseWriter 供 http.ResponseController 等标准工具透传。
func (s *statusWriter) Unwrap() http.ResponseWriter {
	return s.ResponseWriter
}

func (g *Gauge) Add(delta float64, labelPairs ...string) {
	if len(labelPairs) != len(g.labels) {
		panic(fmt.Sprintf("obs: gauge %s expects %d label values, got %d", g.name, len(g.labels), len(labelPairs)))
	}
	key := labelKey(labelPairs)
	val, ok := g.series.Load(key)
	if !ok {
		val, _ = g.series.LoadOrStore(key, &gaugeVal{})
	}
	gv := val.(*gaugeVal)
	gv.mu.Lock()
	gv.val += delta
	gv.mu.Unlock()
}

func normalizeMethod(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut,
		http.MethodPatch, http.MethodDelete, http.MethodOptions,
		http.MethodConnect, http.MethodTrace:
		return m
	default:
		return "OTHER"
	}
}

func statusClass(code int) string {
	switch {
	case code >= 500:
		return "5xx"
	case code >= 400:
		return "4xx"
	case code >= 300:
		return "3xx"
	case code >= 200:
		return "2xx"
	default:
		return "1xx"
	}
}

// FormatProbeTimeout 供测试断言常量（避免魔法数漂移）。
func FormatProbeTimeout() string { return strconv.FormatFloat(probeTimeout.Seconds(), 'f', -1, 64) }
