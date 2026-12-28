package defaults_test

import (
	"context"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/contrib/auth/oidc"
	"github.com/RunningShrimp/ggo/contrib/defaults"
	"github.com/RunningShrimp/ggo/contrib/obs/otel"
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/kit/resilience"
	"github.com/RunningShrimp/ggo/testkit/spitest"
	"github.com/golang-jwt/jwt/v5"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func secret() []byte { return []byte("0123456789abcdef0123456789abcdef") }
func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestEnterpriseHostSuiteRequiresOIDCAndPrivateAdmin(t *testing.T) {
	httpOpt := defaults.WithHTTP(func(*httpx.Server) {})
	keys := defaults.WithOIDC(oidc.WithHS256Secret(secret()))
	for _, opts := range [][]defaults.Option{
		{nil}, {httpOpt}, {keys}, {keys, httpOpt, defaults.WithAdminAddr("0.0.0.0:9091")},
		{keys, httpOpt, defaults.WithLimiter(nil)}, {keys, httpOpt, defaults.WithTracing(nil)},
		{keys, httpOpt, defaults.WithServiceName("")},
	} {
		if _, err := defaults.NewEnterpriseHostSuite(opts...); err == nil {
			t.Fatal("invalid options accepted")
		}
	}
}

func TestComponentLifecycle(t *testing.T) {
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component {
		var server *httpx.Server
		_, err := defaults.NewEnterpriseHostSuite(
			defaults.WithOIDC(oidc.WithHS256Secret(secret())),
			defaults.WithHTTP(func(s *httpx.Server) { server = s }, httpx.WithAddr("127.0.0.1:0")),
		)
		check(t, err)
		return server
	})
}

func TestEnterpriseHostSuiteEndToEnd(t *testing.T) {
	entry, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	defer entry.Close()
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	admin := probe.Addr().String()
	check(t, probe.Close())
	suite, err := defaults.NewEnterpriseHostSuite(
		defaults.WithServiceName("checkout"),
		defaults.WithOIDC(oidc.WithHS256Secret(secret())),
		defaults.WithAdminAddr(admin),
		defaults.WithTracing(otelobs.WithServiceVersion("test")),
		defaults.WithLimiter(resilience.WithGlobal(0.01, 1)),
		defaults.WithHTTP(func(s *httpx.Server) {
			s.Raw("GET", "/cart", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				p, _ := contract.PrincipalFromContext(r.Context())
				_, _ = io.WriteString(w, p.Subject+":"+contract.TraceIDFromContext(r.Context()))
			}), httpx.RequireAuth())
		}, httpx.WithListener(entry)),
	)
	check(t, err)
	h, err := host.New(host.WithSuite(suite), host.WithDrainDelay(0))
	check(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	defer func() {
		cancel()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(3 * time.Second):
			t.Error("host did not stop")
		}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for !h.Ready() {
		if time.Now().After(deadline) {
			t.Fatal("host not ready")
		}
		time.Sleep(time.Millisecond)
	}
	client := &http.Client{Timeout: time.Second}
	defer client.CloseIdleConnections()
	request := func(path, token string, status int) string {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+path, nil)
		check(t, err)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := client.Do(req)
		check(t, err)
		defer res.Body.Close()
		data, err := io.ReadAll(res.Body)
		check(t, err)
		if res.StatusCode != status {
			t.Fatalf("%s got %d %s", path, res.StatusCode, data)
		}
		return string(data)
	}
	request(admin+"/readyz", "", 200)
	cart := entry.Addr().String() + "/cart"
	request(cart, "", 401)
	token, err := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{"sub": "alice", "exp": time.Now().Add(time.Minute).Unix()}).SignedString(secret())
	check(t, err)
	if body := request(cart, token, 200); !strings.HasPrefix(body, "alice:") || len(body) != 38 {
		t.Fatal(body)
	}
	request(cart, token, 429)
	metrics := request(admin+"/metrics", "", 200)
	for _, code := range []string{"200", "429"} {
		if !strings.Contains(metrics, `http_requests_total{method="GET",route="/cart",status="`+code+`"} 1`) {
			t.Fatalf("missing /cart %s metrics", code)
		}
	}
}

func TestEnterpriseHostSuiteTracingOverrideAndRootSpanOrder(t *testing.T) {
	entry, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	defer entry.Close()
	probe, err := net.Listen("tcp", "127.0.0.1:0")
	check(t, err)
	admin := probe.Addr().String()
	check(t, probe.Close())
	rec := tracetest.NewSpanRecorder()
	var mwTraceID string
	suite, err := defaults.NewEnterpriseHostSuite(
		defaults.WithServiceName("default-name"),
		defaults.WithOIDC(oidc.WithHS256Secret(secret())),
		defaults.WithAdminAddr(admin),
		defaults.WithTracing(otelobs.WithServiceName("override-name"), otelobs.WithSpanProcessor(rec)),
		defaults.WithHTTP(func(s *httpx.Server) {
			s.Raw("GET", "/ping", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusOK)
			}), httpx.Public())
		}, httpx.WithListener(entry), httpx.WithMiddleware(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mwTraceID = contract.TraceIDFromContext(r.Context())
				next.ServeHTTP(w, r)
			})
		})),
	)
	check(t, err)
	h, err := host.New(host.WithSuite(suite), host.WithDrainDelay(0))
	check(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- h.Run(ctx) }()
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for !h.Ready() {
		if time.Now().After(deadline) {
			t.Fatal("host not ready")
		}
		time.Sleep(time.Millisecond)
	}
	res, err := http.Get("http://" + entry.Addr().String() + "/ping")
	check(t, err)
	res.Body.Close()
	if mwTraceID == "" {
		t.Fatal("caller middleware did not see root span trace_id")
	}
	spans := rec.Ended()
	if len(spans) != 1 {
		t.Fatalf("expected 1 span, got %d", len(spans))
	}
	var svcName string
	for _, a := range spans[0].Resource().Attributes() {
		if a.Key == attribute.Key("service.name") {
			svcName = a.Value.AsString()
		}
	}
	if svcName != "override-name" {
		t.Fatalf("expected service.name override-name, got %q", svcName)
	}
}
