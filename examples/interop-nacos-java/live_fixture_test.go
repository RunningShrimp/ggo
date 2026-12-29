//go:build interop_live

package interopnacosjava

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	nacosconfig "github.com/RunningShrimp/ggo/contrib/config/nacos"
	otelobs "github.com/RunningShrimp/ggo/contrib/obs/otel"
	nacosregistry "github.com/RunningShrimp/ggo/contrib/registry/nacos"
	sentinelresilience "github.com/RunningShrimp/ggo/contrib/resilience/sentinel"
	grpctransport "github.com/RunningShrimp/ggo/contrib/transport/grpc"
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/client"
	kitcfg "github.com/RunningShrimp/ggo/kit/config"
	"github.com/nacos-group/nacos-sdk-go/v2/clients"
	"github.com/nacos-group/nacos-sdk-go/v2/clients/config_client"
	"github.com/nacos-group/nacos-sdk-go/v2/common/constant"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"
)

func waitLive(t *testing.T, what string, budget time.Duration, check func() error) {
	t.Helper()
	deadline := time.Now().Add(budget)
	for {
		err := check()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %v", what, err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func liveGet(ctx context.Context, c *http.Client, url string, dst any) error {
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return err
	}
	client.InjectHTTP(ctx, req.Header)
	resp, err := c.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: %s", url, resp.Status)
	}
	if dst == nil {
		return nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(dst)
}

func TestLiveNacosReady(t *testing.T) {
	waitLive(t, "Nacos readiness", 120*time.Second, func() error {
		return liveGet(t.Context(), &http.Client{Timeout: time.Second}, "http://127.0.0.1:8848/nacos/v1/console/health/readiness", nil)
	})
}

type liveRelay struct {
	JavaTrace, GoTrace, Endpoint  string
	JavaBaggage, GoLane, GoTenant string
	GrpcPort, MaxItems            int
}

func (got liveRelay) check(trace, endpoint string, port, maxItems int) error {
	want := liveRelay{JavaTrace: trace, GoTrace: trace, Endpoint: endpoint, GrpcPort: port, MaxItems: maxItems}
	// Untrusted inbound Baggage (ggo.tenant) must never populate contract.TenantFromContext.
	want.JavaBaggage, want.GoLane, want.GoTenant = liveBaggage, liveLane, ""
	if got != want {
		return fmt.Errorf("Java relay got %+v want %+v", got, want)
	}
	return nil
}

type liveDrill struct {
	reg           *nacosregistry.Registry
	tp            *otelobs.Provider
	host          *host.Host
	config        config_client.IConfigClient
	client        *http.Client
	entered       chan struct{}
	stop, release context.CancelFunc
	rejected      atomic.Bool
	ruleRejected  atomic.Bool
	wait          func(*testing.T)
}

const (
	liveDataID = "order-svc.json"
	ruleDataID = "order-svc-sentinel.json"
)

func (d *liveDrill) publish(t *testing.T, version, maxItems int) {
	t.Helper()
	body := fmt.Sprintf(`{"version":%d,"maxItems":%d}`, version, maxItems)
	d.publishJSON(t, liveDataID, body)
}

func (d *liveDrill) publishRules(t *testing.T, limit int) {
	t.Helper()
	body := fmt.Sprintf(`[{"resource":"/probe","threshold":%d},{"resource":%q,"threshold":%d}]`, limit, healthpb.Health_Check_FullMethodName, limit)
	d.publishJSON(t, ruleDataID, body)
}

func (d *liveDrill) publishJSON(t *testing.T, id, body string) {
	t.Helper()
	param := vo.ConfigParam{DataId: id, Group: "DEFAULT_GROUP", Type: "json", Content: body}
	if ok, err := d.config.PublishConfig(param); err != nil || !ok {
		t.Fatalf("publish %s: ok=%t, %v", id, ok, err)
	}
	waitLive(t, "published Nacos configuration", 10*time.Second, func() error {
		raw, err := d.config.GetConfig(vo.ConfigParam{DataId: id, Group: param.Group})
		if err != nil {
			return err
		}
		if raw != body {
			return fmt.Errorf("read %q, want %q", raw, body)
		}
		return nil
	})
}

func startLiveDrill(t *testing.T) *liveDrill {
	t.Helper()
	if os.Getenv("GGO_NACOS_LIVE") != "1" {
		// Verify the dedicated Compose fixture before writing anything to Nacos.
		waitLive(t, "Compose sidecar", 120*time.Second, func() error {
			var marker struct{ Fixture string }
			if err := liveGet(t.Context(), &http.Client{Timeout: time.Second}, "http://127.0.0.1:28081/fixture", &marker); err != nil {
				return err
			}
			if marker.Fixture != "ggo-interop-compose" {
				return errors.New("not the gGo Compose sidecar")
			}
			return nil
		})
	}
	d := &liveDrill{entered: make(chan struct{})}
	server := []constant.ServerConfig{{IpAddr: "127.0.0.1", Port: 8848}}
	cfg := constant.ClientConfig{TimeoutMs: 5000, NotLoadCacheAtStart: true, CacheDir: t.TempDir(), LogDir: t.TempDir(), LogLevel: "warn"}
	var err error
	d.config, err = clients.NewConfigClient(vo.NacosClientParam{ServerConfigs: server, ClientConfig: &cfg})
	if err != nil {
		t.Fatal(err)
	}
	d.publish(t, 1, 100)
	d.publishRules(t, 1000)
	ruleCfg := cfg
	ruleCfg.CacheDir, ruleCfg.LogDir = t.TempDir(), t.TempDir()
	rules, err := nacosconfig.New(nacosconfig.WithName("sentinel-source"), nacosconfig.WithDataID(ruleDataID),
		nacosconfig.WithClientConfig(ruleCfg), nacosconfig.WithServerConfigs(server),
		nacosconfig.WithOnError(func(err error) { t.Errorf("Sentinel source: %v", err) }))
	if err != nil {
		t.Fatal(err)
	}
	limiter, err := sentinelresilience.New(sentinelresilience.WithRuleSource(rules), sentinelresilience.WithOnError(func(err error) {
		t.Logf("Sentinel rejected snapshot: %v", err)
		d.ruleRejected.Store(true)
	}))
	if err != nil {
		t.Fatal(err)
	}
	invalid := errors.New("maxItems must be positive")
	src, err := nacosconfig.New(nacosconfig.WithDataID(liveDataID), nacosconfig.WithClient(d.config),
		nacosconfig.WithValidator(func(data []byte) error {
			var c appCfg
			if err := json.Unmarshal(data, &c); err != nil {
				return err
			}
			if c.MaxItems <= 0 {
				return invalid
			}
			return nil
		}),
		nacosconfig.WithOnError(func(err error) {
			if errors.Is(err, invalid) {
				d.rejected.Store(true)
				return
			}
			t.Errorf("Nacos config: %v", err)
		}))
	if err != nil {
		t.Fatal(err)
	}
	settings, err := kitcfg.Watch[appCfg](t.Context(), src, func(err error) { t.Errorf("config watch: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	d.reg, err = nacosregistry.New(nacosregistry.WithServerConfigs(server), nacosregistry.WithClientConfig(cfg))
	if err != nil {
		t.Fatal(err)
	}
	d.tp, err = otelobs.NewProvider(t.Context(), otelobs.WithServiceName("order-svc"))
	if err != nil {
		t.Fatal(err)
	}
	d.client = &http.Client{Transport: d.tp.WrapRoundTripper(nil), Timeout: 20 * time.Second}
	srv, err := httpx.New(httpx.WithAddr("127.0.0.1:0"), httpx.WithMiddleware(d.tp.Middleware()), httpx.WithTraceExtractor(d.tp.TraceExtractor()),
		httpx.WithInvokerMiddleware(limiter.Middleware(), func(next spi.Invoker) spi.Invoker {
			return func(ctx context.Context, m *spi.CallMeta, req any) (any, error) {
				ctx = client.W3CTraceBaggagePropagator{}.Extract(ctx, map[string]string{"baggage": m.Metadata["baggage"]})
				return next(ctx, m, req)
			}
		}))
	if err != nil {
		t.Fatal(err)
	}
	httpx.Get(srv, "/probe", func(ctx context.Context, _ httpx.Empty) (map[string]any, error) {
		c := settings.Get()
		return map[string]any{"trace": contract.TraceIDFromContext(ctx), "maxItems": c.MaxItems, "version": c.Version,
			"lane": client.SwimlaneFromContext(ctx), "tenant": contract.TenantFromContext(ctx)}, nil
	}, httpx.Public())
	release, cancelRelease := context.WithCancel(t.Context())
	d.release = cancelRelease
	httpx.Get(srv, "/hold", func(ctx context.Context, _ httpx.Empty) (string, error) {
		close(d.entered)
		select {
		case <-release.Done():
			return "completed", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}, httpx.Public())
	rpc, err := grpctransport.New(grpctransport.WithAddr("127.0.0.1:0"),
		grpctransport.WithUnaryInterceptors(grpctransport.UnaryInvokerMiddleware(limiter.Middleware())),
		grpctransport.WithMethodPolicy(healthpb.Health_Check_FullMethodName, grpctransport.MethodPolicy{Policy: contract.PolicyPublic}),
		grpctransport.WithRegister(func(s *grpc.Server) { healthpb.RegisterHealthServer(s, health.NewServer()) }))
	if err != nil {
		t.Fatal(err)
	}
	d.host, err = host.New(host.WithComponents(src, rules, limiter, d.reg, d.tp), host.WithTransports(srv, rpc),
		host.WithRegistry(d.reg, spi.ServiceInstance{Name: "order-svc", Ephemeral: true, Metadata: map[string]string{"swimlane": liveLane}}),
		host.WithDrainDelay(15*time.Second), host.WithShutdownTimeout(25*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(t.Context())
	d.stop = stop
	done := make(chan error, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				done <- fmt.Errorf("host panic: %v", rec)
			}
		}()
		done <- d.host.Run(ctx)
	}()
	result := sync.OnceValue(func() error {
		select {
		case err := <-done:
			return err
		case <-time.After(30 * time.Second):
			return errors.New("host shutdown timed out")
		}
	})
	d.wait = func(t *testing.T) {
		t.Helper()
		if err := result(); err != nil {
			t.Errorf("host: %v", err)
		}
	}
	t.Cleanup(func() { d.stop(); d.release(); d.wait(t) })
	return d
}

func (d *liveDrill) checkConfig(ctx context.Context, base string, version int64, items int) error {
	var got appCfg
	if err := liveGet(ctx, d.client, base+"/probe", &got); err != nil {
		return err
	}
	if got.Version != version || got.MaxItems != items {
		return fmt.Errorf("configuration %+v, want version %d maxItems %d", got, version, items)
	}
	return nil
}

func (d *liveDrill) discover(ctx context.Context) (string, string, int, error) {
	java, err := d.reg.Instances(ctx, "java-consumer")
	if err != nil {
		return "", "", 0, err
	}
	if len(java) != 1 || len(java[0].Endpoints) != 1 || java[0].Metadata["fixture"] != "spring-cloud-alibaba" {
		return "", "", 0, fmt.Errorf("Java registration %+v", java)
	}
	goSvc, err := d.reg.Instances(ctx, "order-svc")
	if err != nil {
		return "", "", 0, err
	}
	if len(goSvc) != 1 || len(goSvc[0].Endpoints) != 2 || goSvc[0].Metadata["protocol"] != "http" {
		return "", "", 0, fmt.Errorf("Go registration %+v", goSvc)
	}
	port := goSvc[0].Metadata["grpc.port"]
	n, err := strconv.Atoi(port)
	if err != nil || !slices.Contains(goSvc[0].Endpoints, "grpc://127.0.0.1:"+port) {
		return "", "", 0, fmt.Errorf("invalid gRPC port %q", port)
	}
	if err := rpcProbe(ctx, "127.0.0.1:"+port, codes.OK); err != nil {
		return "", "", 0, err
	}
	return java[0].Endpoints[0], goSvc[0].Endpoints[0], n, nil
}

func rpcProbe(ctx context.Context, addr string, want codes.Code) error {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return err
	}
	defer conn.Close()
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	state, err := healthpb.NewHealthClient(conn).Check(probe, &healthpb.HealthCheckRequest{})
	if status.Code(err) != want || (want == codes.OK && state.GetStatus() != healthpb.HealthCheckResponse_SERVING) {
		return fmt.Errorf("gRPC health %v, %v, want %v", state, err, want)
	}
	return nil
}

func (d *liveDrill) checkLanes(t *testing.T, ctx context.Context, base string, port int) {
	t.Helper()
	sel, err := client.NewSelector(client.WithDiscovery(d.reg))
	if err != nil {
		t.Fatal(err)
	}
	defer sel.Close()
	other := client.ContextWithBaggage(ctx, map[string]string{client.BaggageKeySwimlane: "gray-b"})
	for scheme, want := range map[string]string{"grpc": fmt.Sprintf("grpc://127.0.0.1:%d", port), "http": base} {
		f := client.FilterProtocol(scheme)
		_, _, err := sel.Select(other, "order-svc", f)
		var missing *client.ErrNoMatchingInstances
		if !errors.As(err, &missing) || missing.ActiveLabels["swimlane"] != "gray-b" || missing.TotalDiscovered != 1 {
			t.Fatalf("%s gray-b should fail closed: %v", scheme, err)
		}
		node, done, err := sel.Select(ctx, "order-svc", f)
		if err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		if node.Endpoint != want || node.Metadata["swimlane"] != liveLane {
			err = fmt.Errorf("wrong %s swimlane or endpoint: %+v", scheme, node)
		} else if scheme == "grpc" {
			err = rpcProbe(ctx, strings.TrimPrefix(node.Endpoint, "grpc://"), codes.OK)
		} else {
			err = d.checkConfig(ctx, node.Endpoint, 1, 100)
		}
		done(time.Since(start), err)
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Log("HTTP and gRPC reached gray-a, missing gray-b rejected on both")
}

func (d *liveDrill) checkLimits(t *testing.T, base string, port, wantHTTP int, wantRPC codes.Code) {
	t.Helper()
	waitLive(t, "Sentinel HTTP/gRPC decisions", 20*time.Second, func() error {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, base+"/probe", nil)
		if err != nil {
			return err
		}
		resp, err := d.client.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != wantHTTP {
			return fmt.Errorf("HTTP %s, want %d", resp.Status, wantHTTP)
		}
		return rpcProbe(t.Context(), fmt.Sprintf("127.0.0.1:%d", port), wantRPC)
	})
}
