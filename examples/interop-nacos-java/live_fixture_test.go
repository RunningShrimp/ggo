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
	"sync"
	"sync/atomic"
	"testing"
	"time"

	nacosconfig "github.com/RunningShrimp/ggo/contrib/config/nacos"
	otelobs "github.com/RunningShrimp/ggo/contrib/obs/otel"
	nacosregistry "github.com/RunningShrimp/ggo/contrib/registry/nacos"
	grpctransport "github.com/RunningShrimp/ggo/contrib/transport/grpc"
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
	kitcfg "github.com/RunningShrimp/ggo/kit/config"
	"github.com/nacos-group/nacos-sdk-go/v2/clients"
	"github.com/nacos-group/nacos-sdk-go/v2/clients/config_client"
	"github.com/nacos-group/nacos-sdk-go/v2/common/constant"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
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
	JavaTrace, GoTrace, Endpoint string
	GrpcPort, MaxItems           int
}

func (got liveRelay) check(trace, endpoint string, port, maxItems int) error {
	want := liveRelay{JavaTrace: trace, GoTrace: trace, Endpoint: endpoint, GrpcPort: port, MaxItems: maxItems}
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
	wait          func(*testing.T)
}

const liveDataID = "order-svc.json"

func (d *liveDrill) publish(t *testing.T, version, maxItems int) {
	t.Helper()
	body := fmt.Sprintf(`{"version":%d,"maxItems":%d}`, version, maxItems)
	param := vo.ConfigParam{DataId: liveDataID, Group: "DEFAULT_GROUP", Type: "json", Content: body}
	if ok, err := d.config.PublishConfig(param); err != nil || !ok {
		t.Fatalf("publish version %d: ok=%t, %v", version, ok, err)
	}
	waitLive(t, "published Nacos configuration", 10*time.Second, func() error {
		raw, err := d.config.GetConfig(vo.ConfigParam{DataId: liveDataID, Group: param.Group})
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
		t.Fatal("run scripts/interop_nacos_java.sh in an isolated Podman pod")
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
	srv, err := httpx.New(httpx.WithAddr("127.0.0.1:0"), httpx.WithMiddleware(d.tp.Middleware()), httpx.WithTraceExtractor(d.tp.TraceExtractor()))
	if err != nil {
		t.Fatal(err)
	}
	httpx.Get(srv, "/probe", func(ctx context.Context, _ httpx.Empty) (map[string]any, error) {
		c := settings.Get()
		return map[string]any{"trace": contract.TraceIDFromContext(ctx), "maxItems": c.MaxItems, "version": c.Version}, nil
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
		grpctransport.WithMethodPolicy(healthpb.Health_Check_FullMethodName, grpctransport.MethodPolicy{Policy: contract.PolicyPublic}),
		grpctransport.WithRegister(func(s *grpc.Server) { healthpb.RegisterHealthServer(s, health.NewServer()) }))
	if err != nil {
		t.Fatal(err)
	}
	d.host, err = host.New(host.WithComponents(src, d.reg, d.tp), host.WithTransports(srv, rpc),
		host.WithRegistry(d.reg, spi.ServiceInstance{Name: "order-svc", Ephemeral: true}),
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
	conn, err := grpc.NewClient("127.0.0.1:"+port, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return "", "", 0, err
	}
	defer conn.Close()
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	state, err := healthpb.NewHealthClient(conn).Check(probe, &healthpb.HealthCheckRequest{})
	if err != nil || state.GetStatus() != healthpb.HealthCheckResponse_SERVING {
		return "", "", 0, fmt.Errorf("gRPC health %v, %v", state, err)
	}
	return java[0].Endpoints[0], goSvc[0].Endpoints[0], n, nil
}
