# 在 Gin、Echo 和 Chi 服务中逐步迁移到 gGo

先把新接口放在 `/v2/`，保留旧路由的监听端口。等新入口准备好接管停机、探针和鉴权，再将旧路由整块挂到 `/legacy/`。每次只切换一个路径前缀，回滚时将该前缀的流量切回原入口。

| 既有路由器 | 由外向内（Outside-In），旧框架监听 | 由内向外（Inside-Out），gGo 监听 |
| --- | --- | --- |
| Gin | `g.Any("/v2/*path", gin.WrapH(s))` | `s.Mount("/legacy/", g, httpx.RequireAuth())` |
| Echo v4 | `e.Any("/v2/*", echo.WrapHandler(s))` | `s.Mount("/legacy/", e, httpx.RequireAuth())` |
| Chi v5 | `c.Mount("/v2", s)` | `s.Mount("/legacy/", c, httpx.RequireAuth())` |

## 两个方向的边界

- **由外向内**。在已有路由树上选用上表对应的一行。将完整路径 `/v2/me` 注册给 `httpx.Get`，在启动旧入口前执行 `s.Build()`。只把 `s` 当作处理器，TLS、超时和优雅停机仍由旧服务器控制。确认旧路由中没有重叠的通配符，也没有中间件提前消费请求体。示例中外层没有注册 `/healthz`，可据此核对 gGo 的自动健康端点未被额外挂出。
- **由内向外**。将原有 Gin、Echo 或 Chi 路由器传给 `s.Mount`。示例中的旧路由注册完整的 `/legacy/me`。如果旧路由只认识 `/me`，传入 `http.StripPrefix("/legacy", legacy)`，只去掉一次前缀。移除绕过新鉴权的旧监听地址。旧路由中更细的权限检查继续保留，可从请求上下文读取 `contract.Principal`。
- **接管生命周期**。用 `host.WithTransports(s)` 让 Host 启动和摘流，生产环境将进程上下文交给 `h.Run(ctx)`。TLS 证书由 `httpx.WithTLSConfig` 配置，明确需要明文 HTTP/2 的入口可选 `httpx.WithH2C(true)`。探针按 `Host.Ready()` 与健康检查结果返回状态。外部负载均衡需要时间移除实例时，可用 `host.WithDrainDelay` 设置等待时间。

## 在仓库外复现

从仓库根目录执行以下命令。临时模块使用本地 `core` 和固定的三个框架版本，测试调用真实路由器。由内向外的用例在回环地址绑定随机端口，HTTP 断言通过 `httptest` 调用处理器。

```sh
(
  set -eu
  root="$PWD"
  dir="$(mktemp -d)"
  cd "$dir"
  export GOWORK=off
  go mod init example.com/migration
  go mod edit -go=1.26.0 -toolchain=go1.27.5 \
    -require=github.com/RunningShrimp/ggo/core@v1.0.0 \
    -replace=github.com/RunningShrimp/ggo/core="$root/core"
  go get github.com/gin-gonic/gin@v1.13.0 github.com/labstack/echo/v4@v4.16.6 github.com/go-chi/chi/v5@v5.5.0
  awk '/^```go$/{copy=1;next} /^```$/{copy=0} copy' \
    "$root/docs/guides/migration-strangler-fig.md" > migration_test.go
  test -s migration_test.go
  go mod tidy
  GIN_MODE=release go test -race -count=1 -v ./...
)
```

两组测试各有 Gin、Echo 和 Chi 三个子用例。首先验证 `/v2/me` 的鉴权和路径边界，然后验证新旧接口并行、GET 和 POST 都受保护、旧处理器能拿到认证身份，以及就绪状态随启动和停机从 503 切换到 200 再回到 503。

## 可复制的 migration_test.go

固定令牌仅用于测试。上线时，将 `testAuth{}` 替换成实际的 `contract.Authenticator`。已有 HTTP 校验器也可以直接传给 `httpx.WithAuthVerifier`。将注册函数放到应用包后，在应用模块运行 `ggo check --mode=audit --format=json`，让 GGO004 检查每个端点的显式鉴权策略。

```go
package migration

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/gin-gonic/gin"
	"github.com/go-chi/chi/v5"
	"github.com/labstack/echo/v4"
)

// 测试专用。上线时注入服务已有的 contract.Authenticator。
type testAuth struct{}

func (testAuth) Authenticate(_ context.Context, c contract.Credentials) (contract.Principal, error) {
	if c.Token != "test-only" {
		return contract.Principal{}, errors.New("denied")
	}
	return contract.Principal{Subject: "alice"}, nil
}

func api(t *testing.T) *httpx.Server {
	t.Helper()
	s, err := httpx.New(
		httpx.WithAddr("127.0.0.1:0"),
		httpx.WithAuthVerifier(contract.AuthenticatorToHTTP(testAuth{}, "bearer")),
		httpx.WithReadHeaderTimeout(5*time.Second),
		httpx.WithWriteTimeout(30*time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	type profile struct {
		User string `json:"user"`
	}
	httpx.Get(s, "/v2/me", func(ctx context.Context, _ httpx.Empty) (profile, error) {
		p, _ := contract.PrincipalFromContext(ctx)
		return profile{User: p.Subject}, nil
	}, httpx.RequireAuth())
	return s
}

func check(t *testing.T, h http.Handler, method, path, token string, status int, body string) {
	t.Helper()
	r := httptest.NewRequestWithContext(t.Context(), method, path, nil)
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != status || (body != "" && strings.TrimSpace(w.Body.String()) != body) {
		t.Fatalf("%s %s got %d %q, want %d %q", method, path, w.Code, w.Body, status, body)
	}
}

func TestOutsideIn(t *testing.T) {
	s := api(t)
	if err := s.Build(); err != nil {
		t.Fatal(err)
	}
	g := gin.New()
	g.Any("/v2/*path", gin.WrapH(s))

	e := echo.New()
	e.Any("/v2/*", echo.WrapHandler(s))

	c := chi.NewRouter()
	c.Mount("/v2", s)

	for name, outer := range map[string]http.Handler{"Gin": g, "Echo": e, "Chi": c} {
		t.Run(name, func(t *testing.T) {
			check(t, outer, "GET", "/v2/me", "", 401, "")
			check(t, outer, "GET", "/v2/me", "test-only", 200, `{"user":"alice"}`)
			check(t, outer, "GET", "/v2/unknown", "test-only", 404, "")
			check(t, outer, "GET", "/healthz", "", 404, "")
		})
	}
}

func TestInsideOut(t *testing.T) {
	me := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := contract.PrincipalFromContext(r.Context())
		_, _ = io.WriteString(w, r.Method+" "+p.Subject)
	})
	g := gin.New()
	g.Any("/legacy/me", gin.WrapH(me))

	e := echo.New()
	e.Any("/legacy/me", echo.WrapHandler(me))

	c := chi.NewRouter()
	c.Handle("/legacy/me", me)

	for name, legacy := range map[string]http.Handler{"Gin": g, "Echo": e, "Chi": c} {
		t.Run(name, func(t *testing.T) {
			s := api(t)
			s.Mount("/legacy/", legacy, httpx.RequireAuth())
			h, err := host.New(host.WithTransports(s))
			if err != nil {
				t.Fatal(err)
			}
			s.Raw("GET", "/readyz", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !h.Ready() || !h.HealthRunner().Check(r.Context()).Ready {
					w.WriteHeader(http.StatusServiceUnavailable)
				}
			}), httpx.Public())
			if err := s.Build(); err != nil {
				t.Fatal(err)
			}
			check(t, s, "GET", "/readyz", "", 503, "")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- h.Run(ctx) }()
			deadline := time.After(3 * time.Second)
			for !h.Ready() {
				select {
				case err := <-done:
					t.Fatalf("host exited before ready: %v", err)
				case <-deadline:
					t.Fatal("startup timed out")
				case <-time.After(time.Millisecond):
				}
			}
			check(t, s, "GET", "/readyz", "", 200, "")
			check(t, s, "GET", "/v2/me", "test-only", 200, `{"user":"alice"}`)
			for _, method := range []string{"GET", "POST"} {
				check(t, s, method, "/legacy/me", "", 401, "")
				check(t, s, method, "/legacy/me", "wrong", 401, "")
				check(t, s, method, "/legacy/me", "test-only", 200, method+" alice")
			}
			cancel()
			select {
			case err := <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("shutdown timed out")
			}
			check(t, s, "GET", "/readyz", "", 503, "")
		})
	}
}
```
