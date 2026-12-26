// Package interop_nacos_java implements the REQ-ECO-011 interoperability drill
// between gGo (contrib/config/nacos, contrib/registry/nacos, contrib/obs/otel,
// kit/config.Dynamic[T], core/host, core/httpx) and a Nacos v2 HTTP + Spring Cloud
// Alibaba wire-protocol simulator (httptest.Server).
//
// HONESTY NOTE: No live nacos/nacos-server container or JVM Spring Cloud Alibaba
// process is started here (host lacks JDK/Maven and pulling nacos/nacos-server
// timed out in 15s). This drill exercises the real gGo adapters, HTTP server,
// Host 6-phase lifecycle, Dynamic[T], and OTel W3C propagator over loopback HTTP
// against a faithful Nacos v2 HTTP OpenAPI wire-protocol simulator.
package interopnacosjava

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	nacosconfig "github.com/RunningShrimp/ggo/contrib/config/nacos"
	otelobs "github.com/RunningShrimp/ggo/contrib/obs/otel"
	nacosregistry "github.com/RunningShrimp/ggo/contrib/registry/nacos"
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
	kitcfg "github.com/RunningShrimp/ggo/kit/config"
	"github.com/nacos-group/nacos-sdk-go/v2/model"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

type nacosSim struct {
	mu             sync.Mutex
	configContent  string
	configOnChange func(ns, group, dataID, data string)
	instances      map[string][]model.Instance
	deregisterAt   time.Time
	srv            *httptest.Server
}

func newNacosSim(initialConfig string) *nacosSim {
	s := &nacosSim{
		configContent: initialConfig,
		instances:     make(map[string][]model.Instance),
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /nacos/v2/cs/config", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		data := s.configContent
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": data})
	})
	mux.HandleFunc("POST /nacos/v2/cs/config", func(w http.ResponseWriter, r *http.Request) {
		data := r.FormValue("content")
		s.mu.Lock()
		s.configContent = data
		cb := s.configOnChange
		s.mu.Unlock()
		if cb != nil {
			go cb(r.FormValue("namespaceId"), r.FormValue("group"), r.FormValue("dataId"), data)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": true})
	})
	mux.HandleFunc("POST /nacos/v2/ns/instance", func(w http.ResponseWriter, r *http.Request) {
		port, _ := strconv.ParseUint(r.FormValue("port"), 10, 64)
		weight, _ := strconv.ParseFloat(r.FormValue("weight"), 64)
		ephemeral, _ := strconv.ParseBool(r.FormValue("ephemeral"))
		var meta map[string]string
		_ = json.Unmarshal([]byte(r.FormValue("metadata")), &meta)
		svc := r.FormValue("serviceName")
		inst := model.Instance{
			InstanceId:  fmt.Sprintf("%s#%d#%s", r.FormValue("ip"), port, r.FormValue("clusterName")),
			ServiceName: r.FormValue("groupName") + "@@" + svc,
			Ip:          r.FormValue("ip"),
			Port:        port,
			Weight:      weight,
			ClusterName: r.FormValue("clusterName"),
			Ephemeral:   ephemeral,
			Healthy:     true,
			Enable:      true,
			Metadata:    meta,
		}
		s.mu.Lock()
		s.instances[svc] = append(s.instances[svc], inst)
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": "ok"})
	})
	mux.HandleFunc("DELETE /nacos/v2/ns/instance", func(w http.ResponseWriter, r *http.Request) {
		svc := r.FormValue("serviceName")
		ip := r.FormValue("ip")
		port, _ := strconv.ParseUint(r.FormValue("port"), 10, 64)
		s.mu.Lock()
		s.deregisterAt = time.Now()
		var kept []model.Instance
		for _, inst := range s.instances[svc] {
			if inst.Ip != ip || inst.Port != port {
				kept = append(kept, inst)
			}
		}
		s.instances[svc] = kept
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": "ok"})
	})
	mux.HandleFunc("GET /nacos/v2/ns/instance/list", func(w http.ResponseWriter, r *http.Request) {
		svc := r.URL.Query().Get("serviceName")
		s.mu.Lock()
		list := append([]model.Instance(nil), s.instances[svc]...)
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{"hosts": list}})
	})
	s.srv = httptest.NewServer(mux)
	return s
}

func (s *nacosSim) close() { s.srv.Close() }

func (s *nacosSim) pushConfig(content string) error {
	resp, err := http.PostForm(s.srv.URL+"/nacos/v2/cs/config", url.Values{
		"dataId": {"order-svc.json"}, "group": {"ORDER_GROUP"}, "content": {content},
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	return nil
}

func (s *nacosSim) registerJavaConsumer(ip string, port uint64) error {
	meta, _ := json.Marshal(map[string]string{
		"preserved.register.source": "SPRING_CLOUD",
		"protocol":                  "http",
		"version":                   "2.0.0",
		"namespace":                 "prod",
		"group":                     "ORDER_GROUP",
		"cluster":                   "zone-java",
	})
	resp, err := http.PostForm(s.srv.URL+"/nacos/v2/ns/instance", url.Values{
		"serviceName": {"java-consumer"},
		"groupName":   {"ORDER_GROUP"},
		"clusterName": {"zone-java"},
		"ip":          {ip},
		"port":        {strconv.FormatUint(port, 10)},
		"weight":      {"1.5"},
		"ephemeral":   {"true"},
		"metadata":    {string(meta)},
	})
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	return nil
}

type httpConfigBridge struct{ sim *nacosSim }

func (b httpConfigBridge) GetConfig(vo.ConfigParam) (string, error) {
	resp, err := http.Get(b.sim.srv.URL + "/nacos/v2/cs/config")
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Data string `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", err
	}
	return out.Data, nil
}
func (b httpConfigBridge) ListenConfig(p vo.ConfigParam) error {
	b.sim.mu.Lock()
	b.sim.configOnChange = p.OnChange
	b.sim.mu.Unlock()
	return nil
}
func (b httpConfigBridge) CancelListenConfig(vo.ConfigParam) error {
	b.sim.mu.Lock()
	b.sim.configOnChange = nil
	b.sim.mu.Unlock()
	return nil
}
func (b httpConfigBridge) CloseClient() {}

type httpNamingBridge struct{ sim *nacosSim }

func (b httpNamingBridge) RegisterInstance(p vo.RegisterInstanceParam) (bool, error) {
	meta, _ := json.Marshal(p.Metadata)
	resp, err := http.PostForm(b.sim.srv.URL+"/nacos/v2/ns/instance", url.Values{
		"serviceName": {p.ServiceName},
		"groupName":   {p.GroupName},
		"clusterName": {p.ClusterName},
		"ip":          {p.Ip},
		"port":        {strconv.FormatUint(p.Port, 10)},
		"weight":      {strconv.FormatFloat(p.Weight, 'f', -1, 64)},
		"ephemeral":   {strconv.FormatBool(p.Ephemeral)},
		"metadata":    {string(meta)},
	})
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode == http.StatusOK, nil
}
func (b httpNamingBridge) DeregisterInstance(p vo.DeregisterInstanceParam) (bool, error) {
	q := url.Values{
		"serviceName": {p.ServiceName},
		"ip":          {p.Ip},
		"port":        {strconv.FormatUint(p.Port, 10)},
	}
	req, err := http.NewRequest(http.MethodDelete, b.sim.srv.URL+"/nacos/v2/ns/instance?"+q.Encode(), nil)
	if err != nil {
		return false, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false, err
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode == http.StatusOK, nil
}
func (b httpNamingBridge) SelectInstances(p vo.SelectInstancesParam) ([]model.Instance, error) {
	resp, err := http.Get(b.sim.srv.URL + "/nacos/v2/ns/instance/list?serviceName=" + url.QueryEscape(p.ServiceName))
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		Data struct {
			Hosts []model.Instance `json:"hosts"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out.Data.Hosts, nil
}
func (b httpNamingBridge) Subscribe(*vo.SubscribeParam) error   { return nil }
func (b httpNamingBridge) Unsubscribe(*vo.SubscribeParam) error { return nil }
func (b httpNamingBridge) CloseClient()                         {}

type appCfg struct {
	Version  int64 `json:"version"`
	MaxItems int   `json:"maxItems"`
}

type staticVerifier struct{}

func (staticVerifier) Verify(_ context.Context, r *http.Request) (contract.Principal, error) {
	switch r.Header.Get("Authorization") {
	case "Bearer java-admin":
		return contract.Principal{Subject: "java-consumer", Perms: map[string]struct{}{"order:write": {}}}, nil
	case "Bearer java-reader":
		return contract.Principal{Subject: "java-consumer", Perms: map[string]struct{}{"order:read": {}}}, nil
	default:
		return contract.Principal{}, contract.NewError(contract.KindUnauthenticated, "UNAUTHENTICATED", "missing/bad token")
	}
}

func TestNacosJavaInteropDrill(t *testing.T) {
	sim := newNacosSim(`{"version":1,"maxItems":100}`)
	defer sim.close()

	// Register simulated Spring Cloud Alibaba Java consumer in Nacos.
	if err := sim.registerJavaConsumer("10.0.0.99", 8081); err != nil {
		t.Fatalf("registerJavaConsumer: %v", err)
	}

	var rejected atomic.Int32
	cfgSrc, err := nacosconfig.New(
		nacosconfig.WithDataID("order-svc.json"),
		nacosconfig.WithGroup("ORDER_GROUP"),
		nacosconfig.WithNamespace("prod"),
		nacosconfig.WithFormat(spi.FormatJSON),
		nacosconfig.WithVersionParser(func(data []byte) (int64, error) {
			var c appCfg
			if err := json.Unmarshal(data, &c); err != nil {
				return 0, err
			}
			return c.Version, nil
		}),
		nacosconfig.WithValidator(func(data []byte) error {
			var c appCfg
			if err := json.Unmarshal(data, &c); err != nil {
				return err
			}
			if c.MaxItems <= 0 {
				return errors.New("maxItems must be > 0")
			}
			return nil
		}),
		nacosconfig.WithOnError(func(error) { rejected.Add(1) }),
		nacosconfig.WithClient(httpConfigBridge{sim: sim}),
	)
	if err != nil {
		t.Fatalf("nacosconfig.New: %v", err)
	}

	reg, err := nacosregistry.New(
		nacosregistry.WithNamespace("prod"),
		nacosregistry.WithGroup("ORDER_GROUP"),
		nacosregistry.WithCluster("zone-go"),
		nacosregistry.WithClient(httpNamingBridge{sim: sim}),
	)
	if err != nil {
		t.Fatalf("nacosregistry.New: %v", err)
	}

	// Bidirectional discovery: Go discovers Java Spring Cloud Alibaba consumer.
	javaInsts, err := reg.Instances(context.Background(), "java-consumer")
	if err != nil || len(javaInsts) != 1 {
		t.Fatalf("Go failed to discover Java consumer: %v %+v", err, javaInsts)
	}
	if javaInsts[0].Metadata["preserved.register.source"] != "SPRING_CLOUD" || javaInsts[0].Version != "2.0.0" {
		t.Fatalf("unexpected Java metadata: %+v", javaInsts[0])
	}

	ctx, cancel := context.WithCancel(context.Background())
	dynCfg, err := kitcfg.Watch[appCfg](ctx, cfgSrc, func(error) { rejected.Add(1) })
	if err != nil {
		cancel()
		t.Fatalf("kitcfg.Watch: %v", err)
	}
	if dynCfg.Get().MaxItems != 100 {
		t.Fatalf("expected initial maxItems=100, got %d", dynCfg.Get().MaxItems)
	}

	// OpenTelemetry with in-memory span recorder.
	rec := tracetest.NewSpanRecorder()
	tp, err := otelobs.NewProvider(
		ctx,
		otelobs.WithServiceName("order-svc-go"),
		otelobs.WithSpanProcessor(rec),
	)
	if err != nil {
		cancel()
		t.Fatalf("otelobs.New: %v", err)
	}

	var lastReqMu sync.Mutex
	var lastReqAt time.Time
	srv, err := httpx.New(
		httpx.WithAddr("127.0.0.1:0"),
		httpx.WithAuthVerifier(staticVerifier{}),
		httpx.WithTraceExtractor(tp.TraceExtractor()),
		httpx.WithMiddleware(tp.Middleware()),
	)
	if err != nil {
		cancel()
		t.Fatalf("httpx.New: %v", err)
	}
	httpx.Get(srv, "/api/config", func(context.Context, httpx.Empty) (map[string]any, error) {
		lastReqMu.Lock()
		lastReqAt = time.Now()
		lastReqMu.Unlock()
		return map[string]any{"maxItems": dynCfg.Get().MaxItems}, nil
	}, httpx.Public())
	httpx.Get(srv, "/api/orders", func(context.Context, httpx.Empty) (map[string]any, error) {
		return map[string]any{"ok": true}, nil
	}, httpx.RequirePerm("order:write"))
	httpx.Get(srv, "/api/conflict", func(context.Context, httpx.Empty) (map[string]any, error) {
		return nil, contract.NewError(contract.KindConflict, "CONFLICT", "duplicate order")
	}, httpx.Public())
	httpx.Get(srv, "/api/invalid", func(context.Context, httpx.Empty) (map[string]any, error) {
		return nil, contract.NewError(contract.KindInvalidArgument, "INVALID_ARGUMENT", "bad qty")
	}, httpx.Public())

	goInst := spi.ServiceInstance{
		Name:      "order-svc",
		Namespace: "prod",
		Group:     "ORDER_GROUP",
		Cluster:   "zone-go",
		Version:   "v0.5.0",
		Weight:    2.0,
		Ephemeral: true,
		Metadata:  map[string]string{"protocol": "http"},
	}
	h, err := host.New(
		host.WithComponents(cfgSrc, reg, tp),
		host.WithTransports(srv),
		host.WithRegistry(reg, goInst),
		host.WithDrainDelay(40*time.Millisecond),
		host.WithShutdownTimeout(2*time.Second),
	)
	if err != nil {
		cancel()
		t.Fatalf("host.New: %v", err)
	}

	hostDone := make(chan error, 1)
	go func() { hostDone <- h.Run(ctx) }()

	// Wait until Go service registers itself in Nacos simulator.
	var goAddr string
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if list, err := reg.Instances(context.Background(), "order-svc"); err == nil && len(list) == 1 {
			goAddr = list[0].Endpoints[0]
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if goAddr == "" {
		cancel()
		t.Fatal("Go service did not register in Nacos simulator")
	}
	t.Logf("SIMULATED_NACOS discovery: Go registered at %s", goAddr)

	// 1) Shared OTel trace_id from simulated Java OpenFeign consumer.
	const javaTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	call := func(path, auth string) (int, string) {
		req, _ := http.NewRequest(http.MethodGet, goAddr+path, nil)
		req.Header.Set("traceparent", "00-"+javaTraceID+"-00f067aa0ba902b7-01")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		defer func() { _ = resp.Body.Close() }()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	// 2) Cross-language contract status checks (200 / 401 / 403 / 409 / 400).
	if code, body := call("/api/orders", "Bearer java-admin"); code != 200 {
		t.Fatalf("expected 200, got %d (%s)", code, body)
	}
	if code, _ := call("/api/orders", ""); code != 401 {
		t.Fatalf("expected 401, got %d", code)
	}
	if code, _ := call("/api/orders", "Bearer java-reader"); code != 403 {
		t.Fatalf("expected 403, got %d", code)
	}
	if code, _ := call("/api/conflict", ""); code != 409 {
		t.Fatalf("expected 409, got %d", code)
	}
	if code, _ := call("/api/invalid", ""); code != 400 {
		t.Fatalf("expected 400, got %d", code)
	}

	// Verify shared trace_id recorded in Go server spans.
	var matched bool
	for _, sp := range rec.Ended() {
		if sp.SpanContext().TraceID().String() == javaTraceID {
			matched = true
			break
		}
	}
	if !matched {
		t.Fatalf("expected Go server span with Java trace_id %s", javaTraceID)
	}
	t.Logf("SIMULATED_JAVA_FEIGN otel: matched shared trace_id=%s across %d spans", javaTraceID, len(rec.Ended()))

	// 3) Config hot reload: 100 -> 200 -> invalid -1 retains 200 -> rollback 100.
	waitMaxItems := func(want int) {
		dl := time.Now().Add(2 * time.Second)
		for time.Now().Before(dl) {
			if dynCfg.Get().MaxItems == want {
				return
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for maxItems=%d, got %d", want, dynCfg.Get().MaxItems)
	}
	if err := sim.pushConfig(`{"version":2,"maxItems":200}`); err != nil {
		t.Fatalf("push v2: %v", err)
	}
	waitMaxItems(200)
	if _, body := call("/api/config", ""); !strings.Contains(body, "200") {
		t.Fatalf("expected served maxItems=200, got %s", body)
	}
	if err := sim.pushConfig(`{"version":3,"maxItems":-1}`); err != nil {
		t.Fatalf("push invalid v3: %v", err)
	}
	time.Sleep(60 * time.Millisecond)
	if dynCfg.Get().MaxItems != 200 || rejected.Load() < 1 {
		t.Fatalf("expected invalid -1 rejected retaining 200, got maxItems=%d rejected=%d", dynCfg.Get().MaxItems, rejected.Load())
	}
	if err := sim.pushConfig(`{"version":4,"maxItems":100}`); err != nil {
		t.Fatalf("push rollback v4: %v", err)
	}
	waitMaxItems(100)
	t.Logf("SIMULATED_NACOS config reload: 100 -> 200 -> invalid(-1 rejected, count=%d, retained 200) -> 100", rejected.Load())

	// 4) Rolling deregister-before-drain with continuous traffic & 0 failures.
	var failures atomic.Int32
	var successes atomic.Int32
	stopTraffic := make(chan struct{})
	var trafficWG sync.WaitGroup
	trafficWG.Add(1)
	go func() {
		defer trafficWG.Done()
		for {
			select {
			case <-stopTraffic:
				return
			default:
				resp, err := http.Get(goAddr + "/api/config")
				if err != nil || resp.StatusCode != http.StatusOK {
					failures.Add(1)
					if resp != nil {
						_ = resp.Body.Close()
					}
					return
				}
				_ = resp.Body.Close()
				successes.Add(1)
				time.Sleep(5 * time.Millisecond)
			}
		}
	}()
	time.Sleep(25 * time.Millisecond)
	cancel()
	time.Sleep(30 * time.Millisecond)
	close(stopTraffic)
	trafficWG.Wait()

	if err := <-hostDone; err != nil {
		t.Fatalf("host.Run shutdown error: %v", err)
	}
	if failures.Load() != 0 {
		t.Fatalf("expected 0 failed requests during deregister-before-drain, got %d", failures.Load())
	}
	remaining, err := (httpNamingBridge{sim: sim}).SelectInstances(vo.SelectInstancesParam{ServiceName: "order-svc"})
	if err != nil || len(remaining) != 0 {
		t.Fatalf("expected Go instance deregistered, got %d (%v)", len(remaining), err)
	}
	sim.mu.Lock()
	deregAt := sim.deregisterAt
	sim.mu.Unlock()
	lastReqMu.Lock()
	lastAt := lastReqAt
	lastReqMu.Unlock()
	t.Logf("SIMULATED_NACOS drain: deregister_at=%s last_request_at=%s successes=%d failures=%d",
		deregAt.Format(time.RFC3339Nano), lastAt.Format(time.RFC3339Nano), successes.Load(), failures.Load())
}
