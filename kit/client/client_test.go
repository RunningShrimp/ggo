package client

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
)

type discovery struct {
	items    []spi.ServiceInstance
	updates  chan []spi.ServiceInstance
	done     chan struct{}
	once     sync.Once
	calls    atomic.Int32
	watchErr error
	onStop   func()
}

func (d *discovery) Instances(ctx context.Context, _ string) ([]spi.ServiceInstance, error) {
	d.calls.Add(1)
	return d.items, ctx.Err()
}

func (d *discovery) Watch(context.Context, string) (spi.Watcher, error) {
	if d.watchErr != nil {
		return nil, d.watchErr
	}
	if d.updates == nil {
		return nil, nil
	}
	return d, nil
}

func (d *discovery) Stop() error {
	d.once.Do(func() {
		if d.done != nil {
			close(d.done)
		}
		if d.onStop != nil {
			d.onStop()
		}
	})
	return nil
}

func (d *discovery) Next() ([]spi.ServiceInstance, error) {
	select {
	case n := <-d.updates:
		return n, nil
	case <-d.done:
		return nil, io.EOF
	}
}

func selector(t *testing.T, opts ...SelectorOption) *Selector {
	t.Helper()
	defaults := []SelectorOption{WithDiscovery(&discovery{items: []spi.ServiceInstance{
		{
			ID:        "a",
			Endpoints: []string{"http://a", "grpc://a:1"},
			Metadata:  map[string]string{"version": "1.2", "zone": "us"},
		},
		{
			ID:        "b",
			Endpoints: []string{"grpc://b:2", "https://b"},
			Metadata:  map[string]string{"swimlane": "gray-b"},
		},
	}})}
	s, e := NewSelector(append(defaults, opts...)...)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}

func lane(ctx context.Context, l string) context.Context {
	return ContextWithBaggage(ctx, map[string]string{BaggageKeySwimlane: l})
}

func TestSelectorSwimlaneNoMatchDiagnostic(t *testing.T) {
	s := selector(t, WithProtocol("grpc"))
	_, _, e := s.Select(lane(t.Context(), "gray-a"), "orders")
	var d *ErrNoMatchingInstances
	if !errors.As(e, &d) ||
		d.TotalDiscovered != 2 ||
		d.ActiveLabels["swimlane"] != "gray-a" ||
		d.Stages[len(d.Stages)-1].After != 0 {
		t.Fatalf("%#v", e)
	}
	for _, v := range []struct{ lane, want string }{{"", "grpc://a:1"}, {"gray-b", "grpc://b:2"}} {
		n, done, e := s.Select(lane(t.Context(), v.lane), "orders")
		if e != nil || n.Endpoint != v.want {
			t.Fatalf("%+v %v", n, e)
		}
		done(time.Millisecond, nil)
	}
}

func TestSelectorSwimlaneExplicitFallback(t *testing.T) {
	s := selector(t, WithSwimlaneFallback("base"))
	n, done, e := s.Select(
		lane(t.Context(), "missing"),
		"orders",
		FilterProtocol("http"),
		FilterVersion("1"),
		FilterZone("us"),
	)
	if e != nil || n.Endpoint != "http://a" {
		t.Fatalf("%+v %v", n, e)
	}
	done(0, nil)

	noFallback := selector(t)
	if _, _, e := noFallback.Select(t.Context(), "orders", FilterSwimlane("gray-x")); e == nil {
		t.Fatal("explicit filter ignored without fallback")
	}
	if n, d, e := s.Select(
		t.Context(),
		"orders",
		FilterProtocol("http"),
		FilterSwimlane("gray-x"),
	); e != nil || n.Endpoint != "http://a" {
		t.Fatalf("expected fallback to base for FilterSwimlane, got %+v %v", n, e)
	} else {
		d(0, nil)
	}
}

func TestSelectorP2CPrefersLowerLatency(t *testing.T) {
	b := NewP2CBalancer()
	nodes := []Node{{Endpoint: "slow"}, {Endpoint: "fast"}}
	for _, n := range nodes {
		_, done, e := b.Pick(t.Context(), []Node{n})
		if e != nil {
			t.Fatal(e)
		}
		d := time.Millisecond
		if n.Endpoint == "slow" {
			d *= 100
		}
		done(d, nil)
		done(0, nil)
	}
	for range 100 {
		n, done, e := b.Pick(t.Context(), nodes)
		if e != nil || n.Endpoint != "fast" {
			t.Fatal(n, e)
		}
		done(time.Millisecond, nil)
	}
}

func TestSelectorWRRDistribution(t *testing.T) {
	b := NewWRRBalancer()
	count := 0
	for range 100 {
		n, d, e := b.Pick(t.Context(), []Node{{Endpoint: "a", Weight: 3}, {Endpoint: "b", Weight: 1}})
		if e != nil {
			t.Fatal(e)
		}
		if n.Endpoint == "a" {
			count++
		}
		d(0, nil)
	}
	if count != 75 {
		t.Fatal(count)
	}
}

func TestSelectorSnapshotAndResolver(t *testing.T) {
	d := &discovery{
		items:   []spi.ServiceInstance{{ID: "a", Endpoints: []string{"grpc://a:1"}, Metadata: map[string]string{"x": "a"}}},
		updates: make(chan []spi.ServiceInstance, 1),
		done:    make(chan struct{}),
	}
	s := selector(t, WithDiscovery(d))
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("snapshot panic: %v", r)
				}
			}()
			ns, e := s.Snapshot(t.Context(), "svc")
			if e != nil || ns[0].Metadata["x"] != "a" {
				t.Error(e)
				return
			}
			ns[0].Metadata["x"] = "bad"
			ns[0].Instance.Endpoints[0] = "bad"
		})
	}
	wg.Wait()

	r, e := NewGRPCResolverBuilder(WithResolverSelector(s))
	if e != nil {
		t.Fatal(e)
	}
	got := make(chan string, 2)
	err := r.Subscribe(t.Context(), "svc", func(ns []Node) { got <- ns[0].Endpoint }, func(e error) { t.Error(e) })
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"grpc://a:1", "grpc://b:2"} {
		if i == 1 {
			d.updates <- []spi.ServiceInstance{{ID: "b", Endpoints: []string{want}}}
		}
		select {
		case v := <-got:
			if v != want {
				t.Fatal(v)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("lost update")
		}
	}
	if e := s.Close(); e != nil || d.calls.Load() != 1 {
		t.Fatal(e, d.calls.Load())
	}
	select {
	case <-d.done:
	default:
		t.Fatal("didn't close")
	}
}

func TestPropagatorRoundTripHTTPGRPCMQ(t *testing.T) {
	tp := "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01"
	h := make(http.Header)
	h.Set("Traceparent", tp)
	h.Set("Baggage", "ggo.tenant=foo%20bar,ggo.swimlane=blue,other=secret")

	// ExtractHTTP must never trust inbound ggo.tenant or non-ggo keys.
	ctx := ExtractHTTP(t.Context(), h)
	if contract.TenantFromContext(ctx) != "" || BaggageFromContext(ctx)[BaggageKeyTenant] != "" {
		t.Fatalf("inbound ggo.tenant leaked: tenant=%q baggage=%v", contract.TenantFromContext(ctx), BaggageFromContext(ctx))
	}
	if _, ok := BaggageFromContext(ctx)["other"]; ok {
		t.Fatalf("third-party key should not be extracted into baggage: %v", BaggageFromContext(ctx))
	}

	// Authoritative tenant set on context must propagate outbound.
	ctx = contract.ContextWithTenant(ctx, "real-tenant")
	carrier := map[string]string{}
	p := W3CTraceBaggagePropagator{}
	p.Inject(ctx, carrier)
	msg := spi.Message{}
	InjectMessage(contract.ContextWithTenant(p.Extract(t.Context(), carrier), "real-tenant"), &msg)

	got := ExtractMessage(t.Context(), msg)
	if contract.TenantFromContext(got) != "" || BaggageFromContext(got)[BaggageKeyTenant] != "" {
		t.Fatalf("ExtractMessage trusted ggo.tenant: tenant=%q baggage=%v",
			contract.TenantFromContext(got), BaggageFromContext(got))
	}

	got = contract.ContextWithTenant(got, "real-tenant")
	out := http.Header{}
	InjectHTTP(got, out)
	if msg.TraceParent != tp ||
		contract.TraceIDFromContext(got) != tp[3:35] ||
		SwimlaneFromContext(got) != "blue" ||
		!strings.Contains(msg.Headers["baggage"], "ggo.tenant=real-tenant") ||
		!strings.Contains(out.Get("Baggage"), "ggo.tenant=real-tenant") ||
		strings.Contains(out.Get("Baggage"), "other") ||
		out.Get("Traceparent") != tp {
		t.Fatalf("%v %v", msg, out)
	}

	bad := p.Extract(t.Context(), map[string]string{"baggage": "ggo.tenant=" + strings.Repeat("x", 1025)})
	if len(BaggageFromContext(bad)) != 0 {
		t.Fatal("oversized baggage accepted")
	}
}

func TestPropagatorInjectHTTPMatchesInjectThirdPartyPreservation(t *testing.T) {
	ctx := contract.ContextWithTenant(
		ContextWithBaggage(t.Context(), map[string]string{BaggageKeySwimlane: "blue"}),
		"authoritative",
	)
	h := http.Header{"Baggage": []string{"other=keep", "ggo.tenant=stale,vendor=1"}}
	InjectHTTP(ctx, h)
	got := h.Get("Baggage")
	if !strings.Contains(got, "other=keep") ||
		!strings.Contains(got, "vendor=1") ||
		!strings.Contains(got, "ggo.tenant=authoritative") ||
		strings.Contains(got, "stale") {
		t.Fatalf("InjectHTTP baggage mismatch: %q", got)
	}

	m := map[string]string{"baggage": "other=keep,ggo.tenant=stale,vendor=1"}
	W3CTraceBaggagePropagator{}.Inject(ctx, m)
	if m["baggage"] != got {
		t.Fatalf("InjectHTTP=%q != Inject=%q", got, m["baggage"])
	}
}

func TestPropagatorBlocksTenantForgeryAcrossContexts(t *testing.T) {
	p := W3CTraceBaggagePropagator{}
	cases := []struct {
		name       string
		base       context.Context
		wantTenant string
	}{
		{"pre-auth", t.Context(), ""},
		{"public", contract.ContextWithRequestID(t.Context(), "req-1"), ""},
		{"mq-worker", contract.ContextWithTenant(t.Context(), "worker-tenant"), "worker-tenant"},
		{
			"authenticated",
			contract.ContextWithPrincipal(t.Context(), contract.Principal{Subject: "u1", Tenant: "real"}),
			"real",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hdr := http.Header{}
			hdr.Add("Baggage", "ggo.tenant=victim")
			hdr.Add("Baggage", "ggo.swimlane=canary-a")
			raw := "ggo.tenant=victim,ggo.swimlane=canary-a"
			for name, got := range map[string]context.Context{
				"ExtractHTTP":    ExtractHTTP(tc.base, hdr),
				"Extract":        p.Extract(tc.base, map[string]string{"baggage": raw}),
				"ExtractMessage": ExtractMessage(tc.base, spi.Message{Headers: map[string]string{"baggage": raw}}),
				"ContextWithBaggage": ContextWithBaggage(tc.base, map[string]string{
					BaggageKeyTenant:   "victim",
					BaggageKeySwimlane: "canary-a",
				}),
			} {
				if tenant := contract.TenantFromContext(got); tenant != tc.wantTenant {
					t.Errorf("%s: tenant=%q, want %q", name, tenant, tc.wantTenant)
				}
				bag := BaggageFromContext(got)
				if _, exists := bag[BaggageKeyTenant]; exists {
					t.Errorf("%s: ggo.tenant leaked into baggage: %v", name, bag)
				}
				if bag[BaggageKeySwimlane] != "canary-a" {
					t.Errorf("%s: swimlane lost: %v", name, bag)
				}
			}
		})
	}
}

func TestPropagatorAuthTenantCaseInsensitiveAndPreserveThirdParty(t *testing.T) {
	tp := "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01"
	p := W3CTraceBaggagePropagator{}
	authed := contract.ContextWithPrincipal(t.Context(), contract.Principal{Subject: "u1", Tenant: "real"})
	ctx := p.Extract(authed, map[string]string{"Traceparent": tp, "Baggage": "ggo.tenant=evil,ggo.swimlane=blue"})
	if contract.TenantFromContext(ctx) != "real" ||
		contract.TraceIDFromContext(ctx) != tp[3:35] ||
		SwimlaneFromContext(ctx) != "blue" {
		t.Fatalf("tenant=%q trace=%q lane=%q",
			contract.TenantFromContext(ctx), contract.TraceIDFromContext(ctx), SwimlaneFromContext(ctx))
	}
	mctx := ExtractMessage(authed, spi.Message{Headers: map[string]string{"Traceparent": tp, "Baggage": "ggo.tenant=evil,ggo.canary=1"}})
	if contract.TenantFromContext(mctx) != "real" ||
		contract.TraceIDFromContext(mctx) != tp[3:35] ||
		BaggageFromContext(mctx)[BaggageKeyCanary] != "1" {
		t.Fatalf("msg tenant=%q trace=%q baggage=%v",
			contract.TenantFromContext(mctx), contract.TraceIDFromContext(mctx), BaggageFromContext(mctx))
	}
	carrier := map[string]string{"baggage": "vendor=1,ggo.tenant=stale"}
	p.Inject(ctx, carrier)
	got := carrier["baggage"]
	if !strings.Contains(got, "vendor=1") || !strings.Contains(got, "ggo.tenant=real") || strings.Contains(got, "stale") {
		t.Fatalf("unexpected baggage: %q", got)
	}
}

func TestWatchCancellationWaitsForStop(t *testing.T) {
	d := &discovery{
		items:   []spi.ServiceInstance{{Endpoints: []string{"grpc://a:1"}}},
		updates: make(chan []spi.ServiceInstance),
		done:    make(chan struct{}),
	}
	s := selector(t, WithDiscovery(d))
	if _, e := s.Snapshot(t.Context(), "svc"); e != nil {
		t.Fatal(e)
	}
	if e := s.Close(); e != nil {
		t.Fatal(e)
	}
	select {
	case <-d.done:
	default:
		t.Fatal("leaked watch")
	}
}

type slowDiscovery struct {
	started chan struct{}
	release chan struct{}
	items   []spi.ServiceInstance
	fails   atomic.Int32
}

func (d *slowDiscovery) Instances(ctx context.Context, _ string) ([]spi.ServiceInstance, error) {
	if d.started != nil {
		select {
		case <-d.started:
		default:
			close(d.started)
		}
	}
	if d.release != nil {
		select {
		case <-d.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if d.fails.Add(1) <= 1 && d.release == nil {
		return nil, errors.New("transient")
	}
	return d.items, nil
}

func (d *slowDiscovery) Watch(context.Context, string) (spi.Watcher, error) { return nil, nil }

func TestSelectorInitDecoupledAndResolverRetries(t *testing.T) {
	d := &slowDiscovery{
		started: make(chan struct{}),
		release: make(chan struct{}),
		items:   []spi.ServiceInstance{{ID: "a", Endpoints: []string{"grpc://a:1"}}},
	}
	s := selector(t, WithDiscovery(d), WithInitialTimeout(time.Second))
	c1, cancel1 := context.WithCancel(t.Context())
	errCh := make(chan error, 1)
	go func() {
		_, err := s.Snapshot(c1, "svc")
		errCh <- err
	}()
	<-d.started
	cancel1()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("caller 1 err=%v, want Canceled", err)
	}
	close(d.release)
	ns, err := s.Snapshot(t.Context(), "svc")
	if err != nil || len(ns) != 1 || ns[0].Endpoint != "grpc://a:1" {
		t.Fatalf("caller 2 failed: %v %v", ns, err)
	}

	rd := &slowDiscovery{items: []spi.ServiceInstance{{ID: "b", Endpoints: []string{"grpc://b:2"}}}}
	rs := selector(t, WithDiscovery(rd))
	r, err := NewGRPCResolverBuilder(WithResolverSelector(rs))
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 1)
	var failed atomic.Int32
	err = r.Subscribe(t.Context(), "svc", func(ns []Node) { got <- ns[0].Endpoint }, func(error) { failed.Add(1) })
	if err != nil {
		t.Fatal(err)
	}
	select {
	case v := <-got:
		if v != "grpc://b:2" || failed.Load() == 0 {
			t.Fatalf("got=%q failed=%d", v, failed.Load())
		}
	case <-time.After(time.Second):
		t.Fatal("resolver exited instead of retrying")
	}
}

func TestBalancerPruneColdStartAndInfWeight(t *testing.T) {
	wrr := NewWRRBalancer()
	if _, _, err := wrr.Pick(nil, []Node{{Endpoint: "a"}}); err == nil { //nolint:staticcheck // testing nil context guard
		t.Fatal("expected error for nil context")
	}
	for range 10 {
		n, done, err := wrr.Pick(t.Context(), []Node{
			{Endpoint: "inf", Weight: math.Inf(1)},
			{Endpoint: "nan", Weight: math.NaN()},
		})
		if err != nil || n.Endpoint == "" {
			t.Fatalf("wrr failed: %v %v", n, err)
		}
		done(0, nil)
	}

	p2c := NewP2CBalancer().(*balancer)
	warm := Node{Endpoint: "warm"}
	_, done, err := p2c.Pick(t.Context(), []Node{warm})
	if err != nil {
		t.Fatal(err)
	}
	done(20*time.Millisecond, nil)

	cold := Node{Endpoint: "cold"}
	_, done, err = p2c.Pick(t.Context(), []Node{warm, cold})
	if err != nil {
		t.Fatal(err)
	}
	done(20*time.Millisecond, nil)

	p2c.mu.Lock()
	coldLat := p2c.services[""].entries["|cold"].latency
	p2c.mu.Unlock()
	if coldLat <= 0 {
		t.Fatalf("cold node latency=%v, want > 0", coldLat)
	}

	for i := range 100 {
		_, done, err := p2c.Pick(t.Context(), []Node{{Endpoint: "dep" + strconv.Itoa(i)}})
		if err != nil {
			t.Fatal(err)
		}
		done(time.Millisecond, nil)
	}
	_, done, err = p2c.Pick(t.Context(), []Node{warm})
	if err != nil {
		t.Fatal(err)
	}
	done(time.Millisecond, nil)

	p2c.mu.Lock()
	nScores := len(p2c.services[""].entries)
	p2c.mu.Unlock()
	if nScores > 64 {
		t.Fatalf("departed endpoints not pruned: %d", nScores)
	}
}

func TestBalancerServicePartitionIsolation(t *testing.T) {
	p2c := NewP2CBalancer().(*balancer)
	svcB := Node{Instance: spi.ServiceInstance{Name: "svcB"}, Endpoint: "b1"}
	_, done, err := p2c.Pick(t.Context(), []Node{svcB})
	if err != nil {
		t.Fatal(err)
	}
	done(50*time.Millisecond, nil)

	p2c.mu.Lock()
	before := p2c.services["svcB"].entries["svcB|b1"].latency
	p2c.mu.Unlock()

	for i := range 120 {
		svcA := Node{Instance: spi.ServiceInstance{Name: "svcA"}, Endpoint: "a" + strconv.Itoa(i)}
		_, d, err := p2c.Pick(t.Context(), []Node{svcA})
		if err != nil {
			t.Fatal(err)
		}
		d(time.Millisecond, nil)
	}

	p2c.mu.Lock()
	scB := p2c.services["svcB"].entries["svcB|b1"]
	p2c.mu.Unlock()
	if scB == nil || scB.latency != before {
		t.Fatalf("pruning svcA wiped svcB score: got %+v, want latency %v", scB, before)
	}

	// Verify Selector isolates services even when Instance.Name is empty.
	selP2C := NewP2CBalancer().(*balancer)
	s := selector(t, WithBalancer(selP2C), WithProtocol("http"))
	_, d, err := s.Select(t.Context(), "orders")
	if err != nil {
		t.Fatal(err)
	}
	d(40*time.Millisecond, nil)
	for i := range 100 {
		_, d, err := s.Select(t.Context(), "other-"+strconv.Itoa(i))
		if err != nil {
			t.Fatal(err)
		}
		d(time.Millisecond, nil)
	}
	selP2C.mu.Lock()
	ordersEntry := selP2C.services["orders"].entries["|http://a"]
	selP2C.mu.Unlock()
	if ordersEntry == nil {
		t.Fatal("orders score missing after selecting other services")
	}
}

func TestGRPCResolverBackoffOnImmediateWatchErrorAndValidation(t *testing.T) {
	if _, err := NewGRPCResolverBuilder(
		WithResolverSelector(selector(t)),
		WithResolverTarget(GRPCResolverTarget{Filters: []Filter{nil}}),
	); err == nil {
		t.Fatal("nil filter accepted")
	}
	var typedNil Filter = (*filter)(nil)
	if _, err := NewGRPCResolverBuilder(
		WithResolverSelector(selector(t)),
		WithResolverTarget(GRPCResolverTarget{Filters: []Filter{typedNil}}),
	); err == nil {
		t.Fatal("typed nil filter accepted")
	}

	d := &discovery{
		items:    []spi.ServiceInstance{{ID: "a", Endpoints: []string{"grpc://a:1"}}},
		watchErr: errors.New("watch unsupported"),
	}
	s := selector(t, WithDiscovery(d))
	r, err := NewGRPCResolverBuilder(WithResolverSelector(s))
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Subscribe(nil, "svc", func([]Node) {}, func(error) {}); err == nil { //nolint:staticcheck // testing nil context guard
		t.Fatal("nil context accepted")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Millisecond)
	defer cancel()
	if err := r.Subscribe(ctx, "svc", func([]Node) {}, func(error) {}); err != nil {
		t.Fatal(err)
	}
	<-ctx.Done()
	time.Sleep(20 * time.Millisecond)
	if calls := d.calls.Load(); calls > 8 {
		t.Fatalf("resolver spun without backoff: %d Instances() calls in 120ms", calls)
	}
}

type multiServiceDiscovery struct {
	mu      sync.Mutex
	stopped []string
}

func (d *multiServiceDiscovery) Instances(context.Context, string) ([]spi.ServiceInstance, error) {
	return []spi.ServiceInstance{{ID: "1", Endpoints: []string{"http://node"}}}, nil
}

func (d *multiServiceDiscovery) Watch(_ context.Context, key string) (spi.Watcher, error) {
	return &serviceWatcher{d: d, key: key, done: make(chan struct{})}, nil
}

type serviceWatcher struct {
	d    *multiServiceDiscovery
	key  string
	done chan struct{}
	once sync.Once
}

func (w *serviceWatcher) Next() ([]spi.ServiceInstance, error) {
	<-w.done
	return nil, io.EOF
}

func (w *serviceWatcher) Stop() error {
	w.once.Do(func() {
		close(w.done)
		w.d.mu.Lock()
		w.d.stopped = append(w.d.stopped, w.key)
		w.d.mu.Unlock()
	})
	return nil
}

func TestSelectorHardening(t *testing.T) {
	// Custom filter named "swimlane" must NOT be hijacked.
	customRan := false
	s := selector(t, WithSwimlaneFallback("base"))
	custom := NewFilter("swimlane", func(_ context.Context, ns []Node) []Node {
		customRan = true
		return ns[:1]
	})
	n, done, err := s.Select(t.Context(), "orders", custom)
	if err != nil || !customRan || n.Endpoint != "http://a" {
		t.Fatalf("custom swimlane filter hijacked: ran=%v node=%+v err=%v", customRan, n, err)
	}
	done(0, nil)

	// Fallback warning log must be rate-limited while counter increments on every fallback.
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, nil))
	ls := selector(t, WithSwimlaneFallback("base"), WithLogger(logger))
	for range 50 {
		n, d, err := ls.Select(lane(t.Context(), "missing"), "orders", FilterProtocol("http"))
		if err != nil || n.Endpoint != "http://a" {
			t.Fatalf("fallback failed: %+v %v", n, err)
		}
		d(0, nil)
	}
	if ls.fallbacks.Load() != 50 {
		t.Fatalf("fallbacks=%d, want 50", ls.fallbacks.Load())
	}
	if lines := strings.Count(logBuf.String(), "swimlane fallback"); lines != 1 {
		t.Fatalf("expected 1 rate-limited warning log, got %d:\n%s", lines, logBuf.String())
	}

	// (nil, nil) from Watch keeps cached snapshot without calling onError.
	var watchErrors atomic.Int32
	sd := &discovery{items: []spi.ServiceInstance{{ID: "s", Endpoints: []string{"http://static"}}}}
	ss := selector(t, WithDiscovery(sd), WithOnWatchError(func(error) { watchErrors.Add(1) }))
	if ns, err := ss.Snapshot(t.Context(), "static"); err != nil || len(ns) != 1 || watchErrors.Load() != 0 {
		t.Fatalf("static Watch(nil,nil) failed: ns=%v err=%v watchErrs=%d", ns, err, watchErrors.Load())
	}

	// Selector cache must stay bounded by WithMaxServices and stop evicted watches.
	md := &multiServiceDiscovery{}
	bs := selector(t, WithDiscovery(md), WithMaxServices(4))
	for i := range 20 {
		if _, err := bs.Snapshot(t.Context(), "svc-"+strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	bs.cacheMu.RLock()
	cached := len(bs.cache)
	bs.cacheMu.RUnlock()
	if cached > 4 {
		t.Fatalf("cache unbounded: %d > 4", cached)
	}
	time.Sleep(20 * time.Millisecond)
	md.mu.Lock()
	stopped := len(md.stopped)
	md.mu.Unlock()
	if stopped < 16 {
		t.Fatalf("expected evicted watches to stop, stopped=%d", stopped)
	}
}

type panickingDiscovery struct{}

func (panickingDiscovery) Instances(context.Context, string) ([]spi.ServiceInstance, error) {
	panic("discovery boom")
}

func (panickingDiscovery) Watch(context.Context, string) (spi.Watcher, error) { return nil, nil }

func TestClientGovernanceFixes(t *testing.T) {
	// Selector.load closes st.ready even when Instances panics.
	ps := selector(t, WithDiscovery(panickingDiscovery{}))
	if _, err := ps.Snapshot(t.Context(), "boom"); err == nil || !strings.Contains(err.Error(), "discovery panic") {
		t.Fatalf("expected recovered discovery panic error, got %v", err)
	}

	// Resolve precedence: explicit FilterSwimlane > SwimlaneFromContext > selector default filter.
	d := &discovery{items: []spi.ServiceInstance{
		{ID: "def", Endpoints: []string{"http://def"}, Metadata: map[string]string{"swimlane": "def"}},
		{ID: "ctx", Endpoints: []string{"http://ctx"}, Metadata: map[string]string{"swimlane": "ctx"}},
		{ID: "call", Endpoints: []string{"http://call"}, Metadata: map[string]string{"swimlane": "call"}},
		{ID: "base", Endpoints: []string{"http://base"}},
	}}
	ls := selector(t, WithDiscovery(d), WithFilters(FilterSwimlane("def")))
	if n, done, err := ls.Select(t.Context(), "s"); err != nil || n.Endpoint != "http://def" {
		t.Fatalf("default swimlane failed: %+v %v", n, err)
	} else {
		done(0, nil)
	}
	ctxLane := lane(t.Context(), "ctx")
	if n, done, err := ls.Select(ctxLane, "s"); err != nil || n.Endpoint != "http://ctx" {
		t.Fatalf("ctx swimlane failed: %+v %v", n, err)
	} else {
		done(0, nil)
	}
	if n, done, err := ls.Select(ctxLane, "s", FilterSwimlane("call")); err != nil || n.Endpoint != "http://call" {
		t.Fatalf("explicit FilterSwimlane did not override ctx: %+v %v", n, err)
	} else {
		done(0, nil)
	}
	if n, done, err := ls.Select(ctxLane, "s", FilterSwimlane("base")); err != nil || n.Endpoint != "http://base" {
		t.Fatalf("explicit base FilterSwimlane did not override ctx: %+v %v", n, err)
	} else {
		done(0, nil)
	}

	// evictVictimLocked never evicts pinned entries.
	es := selector(t, WithDiscovery(&multiServiceDiscovery{}), WithMaxServices(1))
	unpin := es.pin("pinned")
	defer unpin()
	if _, err := es.Snapshot(t.Context(), "pinned"); err != nil {
		t.Fatal(err)
	}
	if _, err := es.Snapshot(t.Context(), "other"); err != nil {
		t.Fatal(err)
	}
	es.cacheMu.RLock()
	_, kept := es.cache["pinned"]
	es.cacheMu.RUnlock()
	if !kept {
		t.Fatal("evictVictimLocked evicted a pinned entry")
	}

	// Canary subset pick does not wipe base EWMA scores (no len(ns)*2 trigger).
	p2c := NewP2CBalancer().(*balancer)
	baseNodes := make([]Node, 40)
	for i := range baseNodes {
		baseNodes[i] = Node{Instance: spi.ServiceInstance{Name: "svc"}, Endpoint: "b" + strconv.Itoa(i)}
	}
	_, done, _ := p2c.Pick(t.Context(), []Node{baseNodes[0]})
	done(77*time.Millisecond, nil)
	p2c.mu.Lock()
	wantLat := p2c.services["svc"].entries["svc|b0"].latency
	p2c.mu.Unlock()
	for i := range 80 {
		_, done, _ := p2c.Pick(t.Context(), []Node{{Instance: spi.ServiceInstance{Name: "svc"}, Endpoint: "c" + strconv.Itoa(i%2)}})
		done(time.Millisecond, nil)
	}
	p2c.mu.Lock()
	keptScore := p2c.services["svc"].entries["svc|b0"]
	p2c.mu.Unlock()
	if keptScore == nil || keptScore.latency != wantLat {
		t.Fatalf("canary pick wiped base EWMA score: got %+v, want latency %v", keptScore, wantLat)
	}

	// b.services respects hard cap defaultMaxServices even when all services are fresh.
	capBal := NewP2CBalancer().(*balancer)
	for i := range defaultMaxServices + 100 {
		_, done, _ := capBal.Pick(t.Context(), []Node{{Instance: spi.ServiceInstance{Name: "s" + strconv.Itoa(i)}, Endpoint: "e"}})
		done(time.Millisecond, nil)
	}
	capBal.mu.Lock()
	nSvcs := len(capBal.services)
	capBal.mu.Unlock()
	if nSvcs > defaultMaxServices {
		t.Fatalf("balancer services exceeded cap: %d > %d", nSvcs, defaultMaxServices)
	}

	// WRR resets current weights when candidate membership or weights change.
	wrr := NewWRRBalancer().(*balancer)
	_, _, _ = wrr.Pick(t.Context(), []Node{{Endpoint: "a", Weight: 100}, {Endpoint: "b", Weight: 1}})
	_, _, _ = wrr.Pick(t.Context(), []Node{{Endpoint: "a", Weight: 1}, {Endpoint: "b", Weight: 1}, {Endpoint: "c", Weight: 1}})
	wrr.mu.Lock()
	gotA := wrr.services[""].entries["|a"].current
	gotB := wrr.services[""].entries["|b"].current
	gotC := wrr.services[""].entries["|c"].current
	wrr.mu.Unlock()
	if gotA != -2 || gotB != 1 || gotC != 1 {
		t.Fatalf("WRR current weights not reset on membership/weight change: a=%v b=%v c=%v", gotA, gotB, gotC)
	}

	// W3C baggage percent-encoding, merge on third-party-only inbound header, and nil ctx guards.
	p := W3CTraceBaggagePropagator{}
	if BaggageFromContext(nil) != nil { //nolint:staticcheck // testing nil context guard
		t.Fatal("expected nil baggage for nil ctx")
	}
	p.Inject(nil, map[string]string{}) //nolint:staticcheck // testing nil context guard
	rawVal := "lane,ggo.tenant=evil;p=1=2%3"
	bCtx := ContextWithBaggage(nil, map[string]string{BaggageKeySwimlane: rawVal}) //nolint:staticcheck // testing nil ctx
	carrier := map[string]string{}
	p.Inject(bCtx, carrier)
	if strings.Count(carrier["baggage"], ",") != 0 || strings.Count(carrier["baggage"], ";") != 0 {
		t.Fatalf("baggage delimiter injection not escaped: %q", carrier["baggage"])
	}
	extracted := p.Extract(bCtx, map[string]string{"baggage": "vendor=1"})
	if SwimlaneFromContext(extracted) != rawVal {
		t.Fatalf("third-party-only Extract wiped ctx baggage: got %q", SwimlaneFromContext(extracted))
	}
	roundTrip := p.Extract(t.Context(), carrier)
	if SwimlaneFromContext(roundTrip) != rawVal || contract.TenantFromContext(roundTrip) != "" {
		t.Fatalf("baggage round-trip failed: lane=%q tenant=%q",
			SwimlaneFromContext(roundTrip), contract.TenantFromContext(roundTrip))
	}
}
