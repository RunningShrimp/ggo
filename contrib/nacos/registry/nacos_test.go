package nacosregistry

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/contrib/nacos/internal/nacosx"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/nacos-group/nacos-sdk-go/v2/model"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
)

type fakeNamingClient struct {
	mu           sync.Mutex
	registered   []vo.RegisterInstanceParam
	deregistered []vo.DeregisterInstanceParam
	instances    []model.Instance
	selectErr    error
	regOK        bool
	regErr       error
	deregOK      bool
	deregErr     error
	subCB        func(services []model.Instance, err error)
	unsubCount   int
	unsubErr     error
	closed       bool
	calls        []string
}

func (f *fakeNamingClient) RegisterInstance(param vo.RegisterInstanceParam) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "register")
	f.registered = append(f.registered, param)
	return f.regOK, f.regErr
}

func (f *fakeNamingClient) DeregisterInstance(param vo.DeregisterInstanceParam) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "deregister")
	f.deregistered = append(f.deregistered, param)
	return f.deregOK, f.deregErr
}

func (f *fakeNamingClient) SelectInstances(param vo.SelectInstancesParam) ([]model.Instance, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "select")
	if f.selectErr != nil {
		return nil, f.selectErr
	}
	cp := make([]model.Instance, 0, len(f.instances))
	for _, inst := range f.instances {
		if inst.ServiceName == "" || param.ServiceName == "" || inst.ServiceName == param.ServiceName ||
			strings.HasSuffix(inst.ServiceName, "@@"+param.ServiceName) {
			cp = append(cp, inst)
		}
	}
	return cp, nil
}

func (f *fakeNamingClient) Subscribe(param *vo.SubscribeParam) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "subscribe")
	f.subCB = param.SubscribeCallback
	return nil
}

func (f *fakeNamingClient) Unsubscribe(param *vo.SubscribeParam) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "unsubscribe")
	f.unsubCount++
	f.subCB = nil
	return f.unsubErr
}

func (f *fakeNamingClient) CloseClient() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "close")
	f.closed = true
}

func (f *fakeNamingClient) pushInstances(insts []model.Instance) {
	f.mu.Lock()
	cb := f.subCB
	f.instances = insts
	f.mu.Unlock()
	if cb != nil {
		cb(insts, nil)
	}
}

func TestInterfaceCompliance(t *testing.T) {
	var _ spi.Registry = (*Registry)(nil)
	var _ spi.Discovery = (*Registry)(nil)
	var _ host.Component = (*Registry)(nil)
	var _ host.Starter = (*Registry)(nil)
	var _ host.Stopper = (*Registry)(nil)
	var _ host.HealthChecker = (*Registry)(nil)
}

func TestNewRejectsNilOption(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("expected error for nil option")
	}
}

func TestSpringCloudAlibabaMetadataAlignment(t *testing.T) {
	fc := &fakeNamingClient{regOK: true, deregOK: true}
	reg, err := New(
		WithNamespace("prod"),
		WithGroup("ORDER_GROUP"),
		WithCluster("zone-a"),
		withClient(fc),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	inst := spi.ServiceInstance{
		ID:        "order-1",
		Name:      "order-svc",
		Version:   "v1.2.3",
		Endpoints: []string{"http://10.0.0.5:8080", "grpc://10.0.0.5:9090"},
		Weight:    2.5,
		Ephemeral: true,
		Metadata: map[string]string{
			"preserved.register.source": "SPRING_CLOUD",
			"zone":                      "cn-hangzhou",
		},
	}

	if err := reg.Register(context.Background(), inst); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if len(fc.registered) != 1 {
		t.Fatalf("expected 1 register call, got %d", len(fc.registered))
	}
	got := fc.registered[0]
	if got.Ip != "10.0.0.5" || got.Port != 8080 {
		t.Fatalf("unexpected ip:port %s:%d", got.Ip, got.Port)
	}
	if got.ServiceName != "order-svc" || got.GroupName != "ORDER_GROUP" || got.ClusterName != "zone-a" {
		t.Fatalf("unexpected naming params: %+v", got)
	}
	if got.Weight != 2.5 || !got.Ephemeral || !got.Enable || !got.Healthy {
		t.Fatalf("unexpected flags: %+v", got)
	}
	for k, want := range map[string]string{
		"preserved.register.source": "SPRING_CLOUD",
		"protocol":                  "http",
		"version":                   "v1.2.3",
		"namespace":                 "prod",
		"group":                     "ORDER_GROUP",
		"cluster":                   "zone-a",
		"ephemeral":                 "true",
		"zone":                      "cn-hangzhou",
	} {
		if got.Metadata[k] != want {
			t.Fatalf("metadata[%q] = %q, want %q", k, got.Metadata[k], want)
		}
	}

	// Simulate Spring Cloud Alibaba instance returned by Nacos discovery.
	fc.instances = []model.Instance{{
		InstanceId:  "java-1",
		ServiceName: "ORDER_GROUP@@order-svc",
		Ip:          "10.0.0.9",
		Port:        8081,
		Weight:      1.0,
		ClusterName: "zone-b",
		Ephemeral:   true,
		Healthy:     true,
		Enable:      true,
		Metadata: map[string]string{
			"preserved.register.source": "SPRING_CLOUD",
			"protocol":                  "http",
			"version":                   "2.0.0",
		},
	}}

	list, err := reg.Instances(context.Background(), "order-svc")
	if err != nil {
		t.Fatalf("Instances: %v", err)
	}
	if len(list) != 1 {
		t.Fatalf("expected 1 instance, got %d", len(list))
	}
	if list[0].Name != "order-svc" {
		t.Fatalf("expected @@ group prefix stripped from Name, got %q", list[0].Name)
	}
	if list[0].Namespace != "prod" || list[0].Group != "ORDER_GROUP" || list[0].Cluster != "zone-b" {
		t.Fatalf("unexpected round-trip instance: %+v", list[0])
	}
	if list[0].Version != "2.0.0" || len(list[0].Endpoints) != 1 || list[0].Endpoints[0] != "http://10.0.0.9:8081" {
		t.Fatalf("unexpected version/endpoints: %+v", list[0])
	}
	// When meta["group"] is absent, convertInstance falls back to the @@ group prefix.
	conv := convertInstance(model.Instance{
		ServiceName: "CUSTOM_GRP@@pay-svc",
		Ip:          "10.0.0.10",
		Port:        8082,
		Weight:      1,
		Healthy:     true,
		Enable:      true,
	}, "DEFAULT_GROUP", "public")
	if conv.Name != "pay-svc" || conv.Group != "CUSTOM_GRP" {
		t.Fatalf("expected (pay-svc, CUSTOM_GRP), got (%q, %q)", conv.Name, conv.Group)
	}
}

func TestRegisterFailClosedAndHostLifecycle(t *testing.T) {
	fc := &fakeNamingClient{regOK: false, regErr: errors.New("nacos down"), deregOK: true}
	reg, err := New(withClient(fc))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := reg.Register(context.Background(), spi.ServiceInstance{
		Name:      "svc",
		Endpoints: []string{"http://127.0.0.1:8080"},
	}); err == nil {
		t.Fatal("expected Register to fail closed on error")
	}

	// Host 6-phase integration: register succeeds, deregister runs before OnStop.
	fc2 := &fakeNamingClient{regOK: true, deregOK: true}
	reg2, err := New(withClient(fc2))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	h, err := host.New(
		host.WithComponents(reg2),
		host.WithRegistry(reg2, spi.ServiceInstance{
			Name:      "order-svc",
			Endpoints: []string{"http://127.0.0.1:18080"},
		}),
		host.WithDrainDelay(0),
	)
	if err != nil {
		t.Fatalf("host.New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("cancel panic: %v", r)
			}
		}()
		time.Sleep(30 * time.Millisecond)
		cancel()
	})
	if err := h.Run(ctx); err != nil {
		t.Fatalf("host.Run: %v", err)
	}
	wg.Wait()
	calls := fc2.calls
	if len(calls) != 2 || calls[0] != "register" || calls[1] != "deregister" {
		t.Fatalf("expected [register deregister] for borrowed client, got %v", calls)
	}
}

func TestWatcherSubscribesThenReReadsAndStops(t *testing.T) {
	fc := &fakeNamingClient{
		regOK:   true,
		deregOK: true,
		instances: []model.Instance{{
			Ip: "10.0.0.1", Port: 8080, Weight: 1, Healthy: true, Enable: true,
			Metadata: map[string]string{"protocol": "http"},
		}},
	}
	reg, err := New(withClient(fc))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	w, err := reg.Watch(context.Background(), "order-svc")
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	if fc.calls[0] != "subscribe" || fc.calls[1] != "select" {
		t.Fatalf("expected subscribe-then-re-read, got %v", fc.calls)
	}

	snap1, err := w.Next()
	if err != nil || len(snap1) != 1 || snap1[0].Endpoints[0] != "http://10.0.0.1:8080" {
		t.Fatalf("unexpected snap1: %v %+v", err, snap1)
	}
	fc.pushInstances([]model.Instance{
		{Ip: "10.0.0.1", Port: 8080, Weight: 1, Healthy: true, Enable: true},
		{Ip: "10.0.0.2", Port: 8080, Weight: 1, Healthy: true, Enable: true},
	})
	snap2, err := w.Next()
	if err != nil || len(snap2) != 2 {
		t.Fatalf("unexpected snap2: %v %+v", err, snap2)
	}
	if err := w.Stop(); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if err := w.Stop(); err != nil {
		t.Fatalf("second Stop: %v", err)
	}
	if fc.unsubCount != 1 {
		t.Fatalf("expected 1 unsubscribe, got %d", fc.unsubCount)
	}
}

func TestSubscribeCallbackErrorRetainsAndFiltersUnhealthy(t *testing.T) {
	fc := &fakeNamingClient{
		regOK:   true,
		deregOK: true,
		instances: []model.Instance{
			{Ip: "10.0.0.1", Port: 8080, Weight: 1, Healthy: true, Enable: true},
		},
	}
	reg, err := New(withClient(fc))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	w, err := reg.Watch(context.Background(), "order-svc")
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	defer func() { _ = w.Stop() }()
	_, _ = w.Next() // initial healthy snapshot

	// Callback error must NOT emit an empty slice / wipe healthy snapshot.
	fc.mu.Lock()
	cb := fc.subCB
	fc.mu.Unlock()
	cb(nil, errors.New("transient nacos error"))

	// Push mix of healthy, unhealthy, disabled, zero-weight instances.
	cb([]model.Instance{
		{Ip: "10.0.0.2", Port: 8080, Weight: 1, Healthy: true, Enable: true},
		{Ip: "10.0.0.3", Port: 8080, Weight: 1, Healthy: false, Enable: true},
		{Ip: "10.0.0.4", Port: 8080, Weight: 1, Healthy: true, Enable: false},
		{Ip: "10.0.0.5", Port: 8080, Weight: 0, Healthy: true, Enable: true},
	}, nil)

	snap, err := w.Next()
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	if len(snap) != 1 || snap[0].Endpoints[0] != "http://10.0.0.2:8080" {
		t.Fatalf("expected only healthy enabled weighted instance 10.0.0.2, got %+v", snap)
	}
}

func TestInitTimeoutClosesLateNamingClient(t *testing.T) {
	release := make(chan struct{})
	late := &fakeNamingClient{}
	reg, err := New(
		WithInitTimeout(25*time.Millisecond),
		withClientFactory(func() (namingClient, error) {
			<-release
			return late, nil
		}),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := reg.OnStart(context.Background()); err == nil {
		t.Fatal("expected init timeout error")
	}
	close(release)
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		late.mu.Lock()
		closed := late.closed
		late.mu.Unlock()
		if closed {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("expected late naming client created after init timeout to be closed")
}

func TestRegistryWithNameAndDeregister(t *testing.T) {
	cl := &fakeNamingClient{regOK: true, deregOK: true}
	reg, err := New(WithName("custom-nacos-reg"), WithClient(cl))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if reg.Name() != "custom-nacos-reg" {
		t.Fatalf("Name() = %q, want custom-nacos-reg", reg.Name())
	}
	inst := spi.ServiceInstance{Name: "svc-a", Endpoints: []string{"http://127.0.0.1:8080"}}
	if err := reg.Register(context.Background(), inst); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if err := reg.Deregister(context.Background(), inst); err != nil {
		t.Fatalf("Deregister: %v", err)
	}
	if len(cl.deregistered) != 1 {
		t.Fatalf("deregistered = %d, want 1", len(cl.deregistered))
	}
}

func TestFactoryPanicIsObservable(t *testing.T) {
	s, err := New(withClientFactory(func() (namingClient, error) { panic("factory") }))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if err := s.OnStart(ctx); err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("factory panic was not reported: %v", err)
	}
	if err := s.OnStop(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestStopJoinsAbandonedFactory(t *testing.T) {
	release := make(chan struct{})
	late := &fakeNamingClient{}
	s, err := New(WithInitTimeout(25*time.Millisecond), withClientFactory(func() (namingClient, error) { <-release; return late, nil }))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.OnStart(t.Context()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("init timeout: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()
	if err := s.OnStop(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("OnStop should wait for the abandoned factory: %v", err)
	}
	close(release)
	if err := s.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	late.mu.Lock()
	defer late.mu.Unlock()
	if !late.closed {
		t.Fatal("OnStop returned before late client was closed")
	}
}

type unsubscribePanicClient struct {
	fakeNamingClient
	called chan struct{}
}

func (c *unsubscribePanicClient) Unsubscribe(*vo.SubscribeParam) error {
	close(c.called)
	panic("unsubscribe")
}

func TestWatchCancellationPanicStillClosesClient(t *testing.T) {
	fc := &unsubscribePanicClient{called: make(chan struct{})}
	s, err := New(WithClient(fc))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	w, err := s.Watch(ctx, "svc")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-fc.called:
	case <-time.After(time.Second):
		t.Fatal("unsubscribe not called")
	}
	if err := w.Stop(); err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("unsubscribe panic was not reported: %v", err)
	}
	if err := s.OnStop(t.Context()); err != nil {
		t.Fatalf("already-stopped watcher error must not duplicate in OnStop: %v", err)
	}
	if fc.closed {
		t.Fatal("OnStop closed a caller-borrowed client")
	}
}

func TestWatcherRemovedOnStopAndStaleInitialDoesNotOverwritePush(t *testing.T) {
	fc := &fakeNamingClient{
		regOK:   true,
		deregOK: true,
		instances: []model.Instance{
			{Ip: "10.0.0.1", Port: 8080, Weight: 1, Healthy: true, Enable: true},
		},
	}
	reg, err := New(WithClient(fc))
	if err != nil {
		t.Fatal(err)
	}
	w, err := reg.Watch(t.Context(), "svc")
	if err != nil {
		t.Fatal(err)
	}
	reg.mu.Lock()
	nBefore := len(reg.watchers)
	reg.mu.Unlock()
	if nBefore != 1 {
		t.Fatalf("expected 1 watcher tracked, got %d", nBefore)
	}
	if err := w.Stop(); err != nil {
		t.Fatal(err)
	}
	reg.mu.Lock()
	nAfter := len(reg.watchers)
	reg.mu.Unlock()
	if nAfter != 0 {
		t.Fatalf("expected watcher removed on Stop, got %d", nAfter)
	}

	// Simulate SubscribeCallback firing before initial SelectInstances completes.
	sc := &pushDuringSubscribeClient{
		pushed: model.Instance{Ip: "10.0.0.2", Port: 8080, Weight: 1, Healthy: true, Enable: true},
		stale:  model.Instance{Ip: "10.0.0.1", Port: 8080, Weight: 1, Healthy: true, Enable: true},
	}
	reg2, err := New(WithClient(sc))
	if err != nil {
		t.Fatal(err)
	}
	w2, err := reg2.Watch(t.Context(), "svc")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w2.Stop() }()
	snap, err := w2.Next()
	if err != nil || len(snap) != 1 || snap[0].Endpoints[0] != "http://10.0.0.2:8080" {
		t.Fatalf("stale initial overwrote pushed snapshot: %+v err=%v", snap, err)
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := reg.Watch(canceled, "svc"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled Watch error, got %v", err)
	}
	if nacosx.TimeoutMs(500*time.Microsecond) != 1 {
		t.Fatalf("expected sub-millisecond timeout clamped to 1ms, got %d", nacosx.TimeoutMs(500*time.Microsecond))
	}
}

type pushDuringSubscribeClient struct {
	fakeNamingClient
	pushed model.Instance
	stale  model.Instance
}

func (c *pushDuringSubscribeClient) Subscribe(param *vo.SubscribeParam) error {
	param.SubscribeCallback([]model.Instance{c.pushed}, nil)
	return nil
}

func (c *pushDuringSubscribeClient) SelectInstances(vo.SelectInstancesParam) ([]model.Instance, error) {
	return []model.Instance{c.stale}, nil
}

type blockingRPCClient struct {
	fakeNamingClient
	entered chan struct{}
	release chan struct{}
}

func (c *blockingRPCClient) SelectInstances(vo.SelectInstancesParam) ([]model.Instance, error) {
	close(c.entered)
	<-c.release
	return nil, nil
}

func TestRegistryOnStopWaitsForActiveRPCBeforeClose(t *testing.T) {
	fc := &blockingRPCClient{entered: make(chan struct{}), release: make(chan struct{})}
	reg, err := New(withClientFactory(func() (namingClient, error) { return fc, nil }))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("instances panic: %v", r)
			}
		}()
		_, err := reg.Instances(t.Context(), "svc")
		done <- err
	})
	<-fc.entered
	stopCtx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	if err := reg.OnStop(stopCtx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected OnStop timeout while RPC active, got %v", err)
	}
	fc.mu.Lock()
	closed := fc.closed
	fc.mu.Unlock()
	if closed {
		t.Fatal("CloseClient called while active RPC still running")
	}
	close(fc.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if err := reg.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	fc.mu.Lock()
	defer fc.mu.Unlock()
	if !fc.closed {
		t.Fatal("owned client not closed after RPC finished")
	}
}

func TestEnsureClientSingleflight(t *testing.T) {
	var created atomic.Int32
	gate := make(chan struct{})
	fc := &fakeNamingClient{}
	reg, err := New(withClientFactory(func() (namingClient, error) {
		created.Add(1)
		<-gate
		return fc, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	const n = 8
	clients := make([]namingClient, n)
	errs := make([]error, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("ensureClient panic: %v", r)
				}
			}()
			clients[i], errs[i] = reg.clients.Ensure(t.Context())
		})
	}
	time.Sleep(20 * time.Millisecond)
	close(gate)
	wg.Wait()
	if got := created.Load(); got != 1 {
		t.Fatalf("expected singleflight factory call count 1, got %d", got)
	}
	for i := range n {
		if errs[i] != nil || clients[i] != fc {
			t.Fatalf("caller %d got (%v, %v)", i, clients[i], errs[i])
		}
	}
	if err := reg.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !fc.closed {
		t.Fatal("owned client not closed on OnStop")
	}
}

func TestWatchEmitsEmptyInitialOnEmptyServiceError(t *testing.T) {
	fc := &fakeNamingClient{selectErr: errors.New("instance list is empty!")}
	reg, err := New(WithClient(fc))
	if err != nil {
		t.Fatal(err)
	}
	w, err := reg.Watch(t.Context(), "empty-svc")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = w.Stop() }()
	done := make(chan []spi.ServiceInstance, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("next panic: %v", r)
			}
		}()
		snaps, err := w.Next()
		if err != nil {
			t.Errorf("Next: %v", err)
			return
		}
		done <- snaps
	})
	select {
	case snaps := <-done:
		if len(snaps) != 0 {
			t.Fatalf("expected empty snapshot, got %+v", snaps)
		}
	case <-time.After(time.Second):
		t.Fatal("Watch.Next hung on Nacos empty-service error")
	}
	wg.Wait()
	// Instances() must also return an empty slice rather than erroring on empty Nacos service.
	rows, err := reg.Instances(t.Context(), "empty-svc")
	if err != nil || len(rows) != 0 {
		t.Fatalf("expected empty slice with nil error, got rows=%+v err=%v", rows, err)
	}
}

func TestNewRejectsEmptyConfigAndTypedNilClient(t *testing.T) {
	if _, err := New(); err == nil {
		t.Fatal("expected New() without serverConfigs or client to fail")
	}
	var typedNil *fakeNamingClient
	if _, err := New(WithClient(typedNil)); err == nil {
		t.Fatal("expected typed-nil NamingClient rejected")
	}
}

func TestWatcherNextChecksDoneBeforeBufferedSnapshot(t *testing.T) {
	for range 20 {
		w := &nacosWatcher{
			ch:   make(chan []spi.ServiceInstance, 1),
			done: make(chan struct{}),
		}
		w.ch <- []spi.ServiceInstance{{ID: "stale"}}
		_ = w.Stop()
		if snaps, err := w.Next(); err == nil || snaps != nil {
			t.Fatalf("expected stopped error after Stop, got (%+v, %v)", snaps, err)
		}
	}
}

func TestWatcherStopErrorNotDuplicatedInOnStopAndHealth(t *testing.T) {
	unsubErr := errors.New("unsubscribe failed")
	fc := &fakeNamingClient{unsubErr: unsubErr}
	reg, err := New(WithClient(fc))
	if err != nil {
		t.Fatal(err)
	}
	var nilCtx context.Context
	if err := reg.Health(nilCtx); err == nil {
		t.Fatal("Health accepted nil context")
	}
	if err := reg.OnStart(nilCtx); err == nil {
		t.Fatal("OnStart accepted nil context")
	}
	if err := reg.OnStop(nilCtx); err == nil {
		t.Fatal("OnStop accepted nil context")
	}
	if err := reg.Health(t.Context()); err != nil {
		t.Fatalf("Health failed before stop: %v", err)
	}
	w, err := reg.Watch(t.Context(), "svc")
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Stop(); !errors.Is(err, unsubErr) {
		t.Fatalf("expected unsubscribe error from Stop, got %v", err)
	}
	if err := reg.OnStop(t.Context()); err != nil {
		t.Fatalf("OnStop duplicated prior watcher stop error: %v", err)
	}
	if fc.closed {
		t.Fatal("OnStop closed caller-borrowed client")
	}
	if err := reg.Health(t.Context()); err == nil {
		t.Fatal("expected Health error after OnStop")
	}
}
