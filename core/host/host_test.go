package host_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
)

type eventLog struct {
	mu     sync.Mutex
	events []string
}

func (l *eventLog) add(e string) {
	l.mu.Lock()
	l.events = append(l.events, e)
	l.mu.Unlock()
}

func (l *eventLog) snapshot() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.events)
}

type fakeConfigSource struct {
	log *eventLog
}

func (c *fakeConfigSource) Name() string { return "fake-config" }
func (c *fakeConfigSource) Load(context.Context) (spi.ConfigEvent, error) {
	c.log.add("Config")
	return spi.ConfigEvent{Data: []byte(`{}`), Format: spi.FormatJSON, Version: "v1"}, nil
}
func (c *fakeConfigSource) Watch(context.Context) (<-chan spi.ConfigEvent, error) {
	return nil, nil
}

type fakeComponent struct {
	name     string
	log      *eventLog
	startErr error
	startFn  func(ctx context.Context) error
	stopErr  error
	stopFn   func(ctx context.Context) error
	healthFn func(ctx context.Context) error
	startTag string
	stopTag  string
}

func (c *fakeComponent) Name() string { return c.name }
func (c *fakeComponent) OnStart(ctx context.Context) error {
	if c.startFn != nil {
		if err := c.startFn(ctx); err != nil {
			return err
		}
	}
	if c.startTag != "" {
		c.log.add(c.startTag)
	}
	return c.startErr
}
func (c *fakeComponent) OnStop(ctx context.Context) error {
	if c.stopFn != nil {
		if err := c.stopFn(ctx); err != nil {
			return err
		}
	}
	if c.stopTag != "" {
		c.log.add(c.stopTag)
	}
	return c.stopErr
}
func (c *fakeComponent) Health(ctx context.Context) error {
	if c.healthFn != nil {
		return c.healthFn(ctx)
	}
	return nil
}

type fakeTransport struct {
	name     string
	role     host.TransportRole
	addr     host.EndpointAddr
	log      *eventLog
	bindTag  string
	drainTag string
	bindErr  error
	drainFn  func(ctx context.Context) error
	serveFn  func(ctx context.Context) error
}

func (t *fakeTransport) Name() string             { return t.name }
func (t *fakeTransport) Role() host.TransportRole { return t.role }
func (t *fakeTransport) Bind(context.Context) (host.EndpointAddr, error) {
	if t.bindTag != "" {
		t.log.add(t.bindTag)
	}
	if t.bindErr != nil {
		return host.EndpointAddr{}, t.bindErr
	}
	return t.addr, nil
}
func (t *fakeTransport) Serve(ctx context.Context) error {
	if t.serveFn != nil {
		return t.serveFn(ctx)
	}
	<-ctx.Done()
	return nil
}
func (t *fakeTransport) Drain(ctx context.Context) error {
	if t.drainTag != "" {
		t.log.add(t.drainTag)
	}
	if t.drainFn != nil {
		return t.drainFn(ctx)
	}
	return nil
}

type fakeRegistry struct {
	log        *eventLog
	hostRef    *host.Host
	regErr     error
	onRegister func()
	onDereg    func()
	registered spi.ServiceInstance
}

func (r *fakeRegistry) Register(_ context.Context, inst spi.ServiceInstance) error {
	r.registered = inst
	if r.hostRef != nil && r.hostRef.Ready() {
		r.log.add("ReadyTrue")
	}
	r.log.add("Register")
	if r.onRegister != nil {
		r.onRegister()
	}
	return r.regErr
}

func (r *fakeRegistry) Deregister(context.Context, spi.ServiceInstance) error {
	if r.hostRef != nil && !r.hostRef.Ready() {
		r.log.add("ReadyFalse")
	}
	r.log.add("Deregister")
	if r.onDereg != nil {
		r.onDereg()
	}
	return nil
}

func TestHostSixPhaseLifecycleOrder(t *testing.T) {
	log := &eventLog{}
	cfg := &fakeConfigSource{log: log}

	var workerCtx atomic.Value
	workerAcceptedDuringEntryDrain := false
	compCtxCanceledBeforeStop := false
	workerReady := make(chan struct{})

	compA := &fakeComponent{
		name:     "db",
		log:      log,
		startTag: "StartComponent:db",
		stopTag:  "StopComponent:db",
		healthFn: func(context.Context) error {
			log.add("HealthOK")
			return nil
		},
	}
	var deregAt time.Time
	var drainEntryAt time.Time

	compB := &fakeComponent{
		name:     "cache",
		log:      log,
		startTag: "StartComponent:cache",
		stopTag:  "StopComponent:cache",
		stopFn: func(context.Context) error {
			if wctx, ok := workerCtx.Load().(context.Context); ok && wctx.Err() != nil {
				compCtxCanceledBeforeStop = true
				log.add("CancelCompCtx")
			}
			return nil
		},
	}

	entry := &fakeTransport{
		name:    "http",
		role:    host.RoleEntry,
		addr:    host.EndpointAddr{Protocol: "http", Addr: "127.0.0.1:0"},
		log:     log,
		bindTag: "Bind:http",
		drainFn: func(context.Context) error {
			drainEntryAt = time.Now()
			wctx := workerCtx.Load().(context.Context)
			if wctx.Err() == nil {
				workerAcceptedDuringEntryDrain = true
			}
			log.add("DrainEntry")
			return nil
		},
	}
	worker := &fakeTransport{
		name:     "jobs",
		role:     host.RoleWorker,
		addr:     host.EndpointAddr{Protocol: "jobs", Addr: "inproc"},
		log:      log,
		bindTag:  "Bind:jobs",
		drainTag: "DrainWorker",
		serveFn: func(ctx context.Context) error {
			workerCtx.Store(ctx)
			close(workerReady)
			<-ctx.Done()
			return nil
		},
	}

	sigCh := make(chan os.Signal, 2)
	reg := &fakeRegistry{
		log: log,
		onRegister: func() {
			go func() {
				<-workerReady
				sigCh <- syscall.SIGTERM
			}()
		},
		onDereg: func() {
			deregAt = time.Now()
			log.add("DrainDelay")
		},
	}

	h, err := host.New(
		host.WithConfigSource(cfg),
		host.WithComponents(compA, compB),
		host.WithTransports(entry, worker),
		host.WithRegistry(reg, spi.ServiceInstance{Name: "orders", Namespace: "prod"}),
		host.WithDrainDelay(25*time.Millisecond),
		host.WithShutdownTimeout(2*time.Second),
		host.WithSignalChannel(sigCh),
	)
	if err != nil {
		t.Fatalf("host.New failed: %v", err)
	}
	reg.hostRef = h

	if err := h.Run(context.Background()); err != nil {
		t.Fatalf("host.Run failed: %v", err)
	}

	if !workerAcceptedDuringEntryDrain {
		t.Fatal("expected compCtx to stay alive during DrainEntry so worker accepts tasks")
	}
	if !compCtxCanceledBeforeStop {
		t.Fatal("expected compCtx to be canceled before StopComponent")
	}
	if gap := drainEntryAt.Sub(deregAt); gap < 20*time.Millisecond {
		t.Fatalf("expected DrainDelay between Deregister and DrainEntry, got %v", gap)
	}

	got := log.snapshot()
	want := []string{
		"Config",
		"StartComponent:db",
		"StartComponent:cache",
		"Bind:http",
		"Bind:jobs",
		"HealthOK",
		"ReadyTrue",
		"Register",
		"ReadyFalse",
		"Deregister",
		"DrainDelay",
		"DrainEntry",
		"DrainWorker",
		"CancelCompCtx",
		"StopComponent:cache",
		"StopComponent:db",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("lifecycle order mismatch:\n got: %v\nwant: %v", got, want)
	}
}

func TestHostSecondSignalInterruptsDrainDelay(t *testing.T) {
	sigCh := make(chan os.Signal, 2)
	log := &eventLog{}
	reg := &fakeRegistry{
		log: log,
		onRegister: func() {
			go func() {
				sigCh <- syscall.SIGTERM
				time.Sleep(30 * time.Millisecond)
				sigCh <- syscall.SIGINT
			}()
		},
	}

	entry := &fakeTransport{
		name: "http",
		role: host.RoleEntry,
		addr: host.EndpointAddr{Protocol: "http", Addr: "127.0.0.1:0"},
		log:  log,
	}

	h, err := host.New(
		host.WithTransports(entry),
		host.WithRegistry(reg, spi.ServiceInstance{Name: "svc"}),
		host.WithDrainDelay(5*time.Second),
		host.WithShutdownTimeout(6*time.Second),
		host.WithSignalChannel(sigCh),
	)
	if err != nil {
		t.Fatalf("host.New failed: %v", err)
	}
	reg.hostRef = h

	start := time.Now()
	if err := h.Run(context.Background()); err != nil {
		t.Fatalf("host.Run failed: %v", err)
	}
	elapsed := time.Since(start)
	if elapsed > 1*time.Second {
		t.Fatalf("second signal did not interrupt DrainDelay; elapsed=%v", elapsed)
	}
}

func TestHostRollbackOnStartupFailures(t *testing.T) {
	t.Run("component start error rolls back in reverse", func(t *testing.T) {
		log := &eventLog{}
		c1 := &fakeComponent{name: "c1", log: log, startTag: "start:c1", stopTag: "stop:c1"}
		c2 := &fakeComponent{name: "c2", log: log, startTag: "start:c2", stopTag: "stop:c2", startErr: errors.New("boom")}
		h, err := host.New(host.WithComponents(c1, c2))
		if err != nil {
			t.Fatalf("host.New failed: %v", err)
		}
		if err := h.Run(context.Background()); err == nil {
			t.Fatal("expected error from OnStart failure")
		}
		want := []string{"start:c1", "start:c2", "stop:c1"}
		if got := log.snapshot(); !slices.Equal(got, want) {
			t.Fatalf("rollback mismatch: got %v, want %v", got, want)
		}
	})

	t.Run("register error sets ready false and rolls back", func(t *testing.T) {
		log := &eventLog{}
		c1 := &fakeComponent{name: "c1", log: log, startTag: "start:c1", stopTag: "stop:c1"}
		t1 := &fakeTransport{name: "http", role: host.RoleEntry, log: log, drainTag: "drain:http"}
		reg := &fakeRegistry{log: log, regErr: errors.New("nacos down")}
		h, err := host.New(
			host.WithComponents(c1),
			host.WithTransports(t1),
			host.WithRegistry(reg, spi.ServiceInstance{Name: "svc"}),
		)
		if err != nil {
			t.Fatalf("host.New failed: %v", err)
		}
		reg.hostRef = h
		if err := h.Run(context.Background()); err == nil {
			t.Fatal("expected error from Register failure")
		}
		if h.Ready() {
			t.Fatal("expected Ready() == false after Register failure")
		}
	})
}

func TestHostOptionValidation(t *testing.T) {
	if _, err := host.New(nil); err == nil {
		t.Fatal("expected error for nil option")
	}
	if _, err := host.New(host.WithShutdownTimeout(0)); err == nil {
		t.Fatal("expected error for non-positive shutdown timeout")
	}
	if _, err := host.New(host.WithDrainDelay(-time.Second)); err == nil {
		t.Fatal("expected error for negative drain delay")
	}
	if _, err := host.New(host.WithLogger(nil)); err == nil {
		t.Fatal("expected error for nil logger")
	}
	var nilComp *fakeComponent
	if _, err := host.New(host.WithComponents(nilComp)); err == nil {
		t.Fatal("expected error for typed-nil component")
	}
	if _, err := host.New(host.WithTransports(&fakeTransport{name: "bad", role: host.RoleUnknown})); err == nil {
		t.Fatal("expected error for RoleUnknown transport")
	}
}

func TestHealthRunnerSingleflightAndTimeoutLeak(t *testing.T) {
	t.Run("singleflight and cache window coalesce probes and sanitize errors", func(t *testing.T) {
		var calls atomic.Int32
		comp := &fakeComponent{
			name: "db",
			healthFn: func(context.Context) error {
				calls.Add(1)
				time.Sleep(40 * time.Millisecond)
				return errors.New("secret-db-password-expired")
			},
		}
		hr, err := host.NewHealthRunner(
			host.WithHealthComponents(comp),
			host.WithCacheWindow(300*time.Millisecond),
			host.WithProbeTimeout(500*time.Millisecond),
			host.WithMaxConcurrency(4),
		)
		if err != nil {
			t.Fatalf("NewHealthRunner failed: %v", err)
		}

		const callers = 8
		results := make([]host.HealthReport, callers)
		var wg sync.WaitGroup
		for i := range callers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				results[idx] = hr.Check(context.Background())
			}(i)
		}
		wg.Wait()

		if got := calls.Load(); got != 1 {
			t.Fatalf("expected singleflight to coalesce to 1 call, got %d", got)
		}
		for i, r := range results {
			if r.Status != "degraded" || r.Ready {
				t.Fatalf("caller %d unexpected report: %+v", i, r)
			}
			if r.Checks["db"] != "degraded" {
				t.Fatalf("caller %d leaked raw error: %q", i, r.Checks["db"])
			}
		}

		// Cached read within window should not call probe again.
		cached := hr.Check(context.Background())
		if cached.Status != "degraded" || calls.Load() != 1 {
			t.Fatalf("expected cached result with 1 total call, got calls=%d", calls.Load())
		}
	})

	t.Run("probe ignoring cancel times out without blocking caller", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)

		stuck := &fakeComponent{
			name: "stuck",
			healthFn: func(context.Context) error {
				<-release
				return nil
			},
		}
		hr, err := host.NewHealthRunner(
			host.WithHealthComponents(stuck),
			host.WithProbeTimeout(50*time.Millisecond),
			host.WithCacheWindow(0),
		)
		if err != nil {
			t.Fatalf("NewHealthRunner failed: %v", err)
		}

		start := time.Now()
		rep := hr.Check(context.Background())
		elapsed := time.Since(start)
		if elapsed > 400*time.Millisecond {
			t.Fatalf("health runner blocked on unresponsive probe: elapsed=%v", elapsed)
		}
		if rep.Status != "degraded" || rep.Ready || rep.Checks["stuck"] != "degraded" {
			t.Fatalf("unexpected report: %+v", rep)
		}
	})

	t.Run("probe panic is recovered", func(t *testing.T) {
		panicky := &fakeComponent{
			name: "panicky",
			healthFn: func(context.Context) error {
				panic("unexpected nil pointer")
			},
		}
		hr, err := host.NewHealthRunner(
			host.WithHealthComponents(panicky),
			host.WithCacheWindow(0),
		)
		if err != nil {
			t.Fatalf("NewHealthRunner failed: %v", err)
		}
		rep := hr.Check(context.Background())
		if rep.Status != "degraded" || rep.Ready || rep.Checks["panicky"] != "degraded" {
			t.Fatalf("unexpected panic report: %+v", rep)
		}
	})

	t.Run("leader honors ctx.Done while slow sequential probes finish in background", func(t *testing.T) {
		p1Started := make(chan struct{})
		release := make(chan struct{})
		var p1Calls, p2Calls atomic.Int32

		p1 := &fakeComponent{
			name: "p1",
			healthFn: func(context.Context) error {
				if p1Calls.Add(1) == 1 {
					close(p1Started)
					<-release
				}
				return nil
			},
		}
		p2 := &fakeComponent{
			name: "p2",
			healthFn: func(context.Context) error {
				p2Calls.Add(1)
				return nil
			},
		}

		hr, err := host.NewHealthRunner(
			host.WithHealthComponents(p1, p2),
			host.WithMaxConcurrency(1),
			host.WithProbeTimeout(500*time.Millisecond),
			host.WithCacheWindow(0),
		)
		if err != nil {
			t.Fatalf("NewHealthRunner failed: %v", err)
		}

		leaderCtx, cancelLeader := context.WithCancel(context.Background())
		done := make(chan host.HealthReport, 1)
		go func() {
			done <- hr.Check(leaderCtx)
		}()

		<-p1Started
		cancelAt := time.Now()
		cancelLeader()

		rep := <-done
		if elapsed := time.Since(cancelAt); elapsed > 150*time.Millisecond {
			t.Fatalf("leader Check did not return promptly on ctx.Done: elapsed=%v", elapsed)
		}
		if rep.Status != "degraded" || rep.Ready {
			t.Fatalf("expected degraded report on canceled leader, got %+v", rep)
		}

		close(release)
		// Wait briefly for the background coordinator to clear inflight and finish p2.
		deadline := time.Now().Add(500 * time.Millisecond)
		for p2Calls.Load() < 1 && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if p2Calls.Load() < 1 {
			t.Fatal("expected background coordinator to finish p2")
		}

		// Subsequent call must succeed once inflight is cleared.
		after := hr.Check(context.Background())
		if after.Status != "ok" || !after.Ready {
			t.Fatalf("expected healthy report after inflight cleared, got %+v", after)
		}
	})
}

func TestHostRecoversTransportServePanic(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))

	log := &eventLog{}
	comp := &fakeComponent{name: "db", log: log, startTag: "Start:db", stopTag: "Stop:db"}
	registeredCh := make(chan struct{})
	panicGate := make(chan struct{})

	entry := &fakeTransport{
		name:     "http",
		role:     host.RoleEntry,
		addr:     host.EndpointAddr{Protocol: "http", Addr: "127.0.0.1:0"},
		log:      log,
		drainTag: "Drain:http",
		serveFn: func(context.Context) error {
			<-panicGate
			panic("boom-in-serve")
		},
	}
	reg := &fakeRegistry{
		log: log,
		onRegister: func() {
			close(registeredCh)
			close(panicGate)
		},
	}

	h, err := host.New(
		host.WithLogger(logger),
		host.WithComponents(comp),
		host.WithTransports(entry),
		host.WithRegistry(reg, spi.ServiceInstance{Name: "svc"}),
		host.WithShutdownTimeout(2*time.Second),
	)
	if err != nil {
		t.Fatalf("host.New failed: %v", err)
	}
	reg.hostRef = h

	runErr := h.Run(context.Background())
	if runErr == nil || !strings.Contains(runErr.Error(), "panicked") {
		t.Fatalf("expected serve panic error from Host.Run, got: %v", runErr)
	}
	if h.Ready() {
		t.Fatal("expected Ready() == false after Serve panic shutdown")
	}

	want := []string{"Start:db", "ReadyTrue", "Register", "ReadyFalse", "Deregister", "Drain:http", "Stop:db"}
	if got := log.snapshot(); !slices.Equal(got, want) {
		t.Fatalf("panic shutdown order mismatch:\n got: %v\nwant: %v", got, want)
	}

	logged := logBuf.String()
	if count := strings.Count(logged, "transport serve panic"); count != 1 {
		t.Fatalf("expected panic logged exactly once, got %d; log=%s", count, logged)
	}
	if !strings.Contains(logged, "boom-in-serve") {
		t.Fatalf("expected panic value in internal log, got: %s", logged)
	}
}

type watchConfigSource struct {
	ch chan spi.ConfigEvent
}

func (w *watchConfigSource) Name() string { return "watch-cfg" }
func (w *watchConfigSource) Load(context.Context) (spi.ConfigEvent, error) {
	return spi.ConfigEvent{Data: []byte("v1"), Format: spi.FormatYAML, Version: "1"}, nil
}
func (w *watchConfigSource) Watch(context.Context) (<-chan spi.ConfigEvent, error) {
	return w.ch, nil
}

func TestHostConfigHandlerAndWatchAndHealthRunner(t *testing.T) {
	ch := make(chan spi.ConfigEvent, 1)
	src := &watchConfigSource{ch: ch}
	var versions []string
	var mu sync.Mutex
	reloaded := make(chan struct{}, 1)
	sigCh := make(chan os.Signal, 1)
	h, err := host.New(
		host.WithConfigSource(src),
		host.WithConfigHandler(func(_ context.Context, ev spi.ConfigEvent) error {
			mu.Lock()
			versions = append(versions, ev.Version)
			mu.Unlock()
			if ev.Version == "2" {
				reloaded <- struct{}{}
			}
			return nil
		}),
		host.WithSignalChannel(sigCh),
	)
	if err != nil {
		t.Fatalf("host.New: %v", err)
	}
	if h.HealthRunner() == nil {
		t.Fatal("HealthRunner must not be nil")
	}
	done := make(chan error, 1)
	go func() { done <- h.Run(context.Background()) }()
	ch <- spi.ConfigEvent{Data: []byte("v2"), Format: spi.FormatYAML, Version: "2"}
	select {
	case <-reloaded:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for config watch reload")
	}
	sigCh <- syscall.SIGTERM
	if err := <-done; err != nil {
		t.Fatalf("host.Run: %v", err)
	}
	mu.Lock()
	got := slices.Clone(versions)
	mu.Unlock()
	if !slices.Equal(got, []string{"1", "2"}) {
		t.Fatalf("config versions = %v, want [1 2]", got)
	}
}

func TestRegisterEntryMetadataWithoutOverwritingExplicitKeys(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	reg := &fakeRegistry{log: new(eventLog), onRegister: cancel}
	user := map[string]string{"endpoint.http.zone": "explicit"}
	entry := func(name string, role host.TransportRole) *fakeTransport {
		return &fakeTransport{name: name, role: role, addr: host.EndpointAddr{Protocol: name, Addr: "localhost:80", Metadata: map[string]string{"zone": "auto"}}}
	}
	h, err := host.New(host.WithRegistry(reg, spi.ServiceInstance{Name: "svc", Metadata: user}), host.WithTransports(entry("http", host.RoleEntry), entry("grpc", host.RoleEntry), entry("admin", host.RoleAdmin)))
	if err != nil {
		t.Fatal(err)
	}
	if err = h.Run(ctx); err != nil {
		t.Fatal(err)
	}
	got := reg.registered
	if len(got.Endpoints) != 2 || len(got.Metadata) != 2 || got.Metadata["endpoint.grpc.zone"] != "auto" || got.Metadata["endpoint.http.zone"] != "explicit" || len(user) != 1 {
		t.Fatalf("registered %+v original %+v", got, user)
	}
}
