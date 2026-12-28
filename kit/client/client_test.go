package client

import (
	"context"
	"errors"
	"io"
	"math"
	"net/http"
	"net/url"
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
	items   []spi.ServiceInstance
	updates chan []spi.ServiceInstance
	done    chan struct{}
	once    sync.Once
	calls   atomic.Int32
}

func (d *discovery) Instances(ctx context.Context, _ string) ([]spi.ServiceInstance, error) {
	d.calls.Add(1)
	return d.items, ctx.Err()
}
func (d *discovery) Watch(context.Context, string) (spi.Watcher, error) {
	if d.updates == nil {
		return nil, nil
	}
	return d, nil
}
func (d *discovery) Stop() error { d.once.Do(func() { close(d.done) }); return nil }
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
	s, e := NewSelector(append([]SelectorOption{WithDiscovery(&discovery{items: []spi.ServiceInstance{
		{ID: "a", Endpoints: []string{"http://a", "grpc://a:1"}, Metadata: map[string]string{"version": "1.2", "zone": "us"}},
		{ID: "b", Endpoints: []string{"grpc://b:2", "https://b"}, Metadata: map[string]string{"swimlane": "gray-b"}},
	}})}, opts...)...)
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
	if !errors.As(e, &d) || d.TotalDiscovered != 2 || d.ActiveLabels["swimlane"] != "gray-a" || d.Stages[len(d.Stages)-1].After != 0 {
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
	n, done, e := s.Select(lane(t.Context(), "missing"), "orders", FilterProtocol("http"), FilterVersion("1"), FilterZone("us"))
	if e != nil || n.Endpoint != "http://a" {
		t.Fatalf("%+v %v", n, e)
	}
	done(0, nil)
	noFallback := selector(t)
	if _, _, e := noFallback.Select(t.Context(), "orders", FilterSwimlane("gray-x")); e == nil {
		t.Fatal("explicit filter ignored without fallback")
	}
	if n, d, e := s.Select(t.Context(), "orders", FilterProtocol("http"), FilterSwimlane("gray-x")); e != nil || n.Endpoint != "http://a" {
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
	d := &discovery{items: []spi.ServiceInstance{{ID: "a", Endpoints: []string{"grpc://a:1"}, Metadata: map[string]string{"x": "a"}}}, updates: make(chan []spi.ServiceInstance, 1), done: make(chan struct{})}
	s := selector(t, WithDiscovery(d))
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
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
	if e := r.Subscribe(t.Context(), "svc", func(ns []Node) { got <- ns[0].Endpoint }, func(e error) { t.Error(e) }); e != nil {
		t.Fatal(e)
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

type round func(*http.Request) (*http.Response, error)

func (r round) RoundTrip(q *http.Request) (*http.Response, error) { return r(q) }

type breaker struct{ calls int }

func (b *breaker) Execute(ctx context.Context, f func(context.Context) error) error {
	b.calls++
	return f(ctx)
}
func outgoing(t *testing.T, rt round, opts ...OutboundOption) *OutboundClient {
	c, e := NewOutboundClient(append([]OutboundOption{WithBaseTransport(rt), WithMaxAttempts(3)}, opts...)...)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { c.Close() })
	return c
}
func request(t *testing.T, c *OutboundClient, ctx context.Context, method string) *http.Response {
	req, _ := http.NewRequestWithContext(ctx, method, "http://orders/q", nil)
	r, e := c.RoundTrip(req)
	if e != nil {
		t.Fatal(e)
	}
	r.Body.Close()
	return r
}
func reply(code int) *http.Response {
	return &http.Response{StatusCode: code, Body: http.NoBody, Header: make(http.Header)}
}
func TestOutboundRetryBudgetPreventsStorm(t *testing.T) {
	var n atomic.Int32
	c := outgoing(t, func(q *http.Request) (*http.Response, error) { n.Add(1); return reply(503), nil }, WithRetryBudget(0, 2), WithBreakerFactory(func(string) Breaker { return &breaker{} }))
	for range 10 {
		request(t, c, t.Context(), "GET")
	}
	if n.Load() != 12 {
		t.Fatal(n.Load())
	}
}
func TestOutboundRespectsRetryAfterAndDeadline(t *testing.T) {
	n := 0
	c := outgoing(t, func(q *http.Request) (*http.Response, error) {
		n++
		resp := reply(429)
		resp.Header.Set("Retry-After", "4")
		return resp, nil
	}, WithMaxRetryAfter(5*time.Second))
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if request(t, c, ctx, "GET").StatusCode != 429 || n != 1 {
		t.Fatal(n)
	}
}
func TestOutboundBreakerOutsideRetry(t *testing.T) {
	b := new(breaker)
	n := 0
	c := outgoing(t, func(q *http.Request) (*http.Response, error) {
		n++
		if q.URL.Host != "a" {
			t.Fatal(q.URL)
		}
		return reply(503), nil
	}, WithSelector(selector(t)), WithBreakerFactory(func(string) Breaker { return b }))
	request(t, c, t.Context(), "GET")
	request(t, c, t.Context(), "POST")
	if b.calls != 2 || n != 4 {
		t.Fatal(b.calls, n)
	}
}
func TestPropagatorRoundTripHTTPGRPCMQ(t *testing.T) {
	tp := "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01"
	h := make(http.Header)
	h.Set("Traceparent", tp)
	h.Set("Baggage", "ggo.tenant=foo%20bar,ggo.swimlane=blue,other=secret")
	ctx := ExtractHTTP(t.Context(), h)
	carrier := map[string]string{}
	p := W3CTraceBaggagePropagator{}
	p.Inject(ctx, carrier)
	msg := spi.Message{}
	InjectMessage(p.Extract(t.Context(), carrier), &msg)
	got := ExtractMessage(t.Context(), msg)
	out := http.Header{}
	InjectHTTP(got, out)
	if msg.TraceParent != tp || contract.TraceIDFromContext(got) != tp[3:35] || contract.TenantFromContext(got) != "foo bar" || SwimlaneFromContext(got) != "blue" || strings.Contains(out.Get("Baggage"), "other") || out.Get("Traceparent") != tp {
		t.Fatalf("%v %v", msg, out)
	}
	bad := p.Extract(t.Context(), map[string]string{"baggage": "ggo.tenant=" + strings.Repeat("x", 1025)})
	if len(BaggageFromContext(bad)) != 0 {
		t.Fatal("oversized baggage accepted")
	}
}

func TestOutboundRejectsNilAndBoundsHTTPClient(t *testing.T) {
	if c, e := NewOutboundClient(nil); e == nil || c != nil {
		t.Fatalf("partially initialized client %v, %v", c, e)
	}
	c, e := NewOutboundClient()
	if e != nil || c.HTTPClient().Timeout <= 0 {
		t.Fatal("HTTP client must have a nonzero timeout")
	}
}
func TestOutboundExplicitTransientFailuresOnly(t *testing.T) {
	var n int
	c, e := NewOutboundClient(WithMaxAttempts(1), WithBaseTransport(round(func(r *http.Request) (*http.Response, error) { n++; return reply(503), nil })))
	if e != nil {
		t.Fatal(e)
	}
	for range 5 {
		request(t, c, t.Context(), "GET")
	}
	r, _ := http.NewRequestWithContext(t.Context(), "GET", "http://orders/", nil)
	if _, e := c.RoundTrip(r); !errors.Is(e, ErrCircuitOpen) || n != 5 {
		t.Fatal(e, n)
	}
	r.URL.Host = "products"
	if _, e := c.RoundTrip(r); e != nil || n != 6 {
		t.Fatal("breaker leaked to another service", e, n)
	}
}

func TestWatchCancellationWaitsForStop(t *testing.T) {
	d := &discovery{items: []spi.ServiceInstance{{Endpoints: []string{"grpc://a:1"}}}, updates: make(chan []spi.ServiceInstance), done: make(chan struct{})}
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
func TestOutboundAttemptCancellationFollowsBody(t *testing.T) {
	var active context.Context
	c := outgoing(t, func(q *http.Request) (*http.Response, error) { active = q.Context(); return reply(200), nil }, WithAttemptTimeout(time.Minute))
	r, _ := http.NewRequestWithContext(t.Context(), "GET", "http://orders/hello", nil)
	res, e := c.RoundTrip(r)
	if e != nil || active.Err() != nil {
		t.Fatal("early cancellation", e)
	}
	res.Body.Close()
	if !errors.Is(active.Err(), context.Canceled) {
		t.Fatal("attempt context retained")
	}
}
func TestPropagatorRejectsUntrustedBaggage(t *testing.T) {
	h := http.Header{"Baggage": []string{"other=secret"}}
	InjectHTTP(t.Context(), h)
	if h.Get("Baggage") != "" {
		t.Fatal("untrusted key forwarded")
	}
}

func TestPropagatorAuthTenantCaseInsensitiveAndPreserveThirdParty(t *testing.T) {
	tp := "00-0123456789abcdef0123456789abcdef-0123456789abcdef-01"
	p := W3CTraceBaggagePropagator{}
	authed := contract.ContextWithPrincipal(t.Context(), contract.Principal{Subject: "u1", Tenant: "real"})
	ctx := p.Extract(authed, map[string]string{"Traceparent": tp, "Baggage": "ggo.tenant=evil,ggo.swimlane=blue"})
	if contract.TenantFromContext(ctx) != "real" || contract.TraceIDFromContext(ctx) != tp[3:35] || SwimlaneFromContext(ctx) != "blue" {
		t.Fatalf("tenant=%q trace=%q lane=%q", contract.TenantFromContext(ctx), contract.TraceIDFromContext(ctx), SwimlaneFromContext(ctx))
	}
	mctx := ExtractMessage(authed, spi.Message{Headers: map[string]string{"Traceparent": tp, "Baggage": "ggo.tenant=evil,ggo.canary=1"}})
	if contract.TenantFromContext(mctx) != "real" || contract.TraceIDFromContext(mctx) != tp[3:35] || BaggageFromContext(mctx)[BaggageKeyCanary] != "1" {
		t.Fatalf("msg tenant=%q trace=%q baggage=%v", contract.TenantFromContext(mctx), contract.TraceIDFromContext(mctx), BaggageFromContext(mctx))
	}
	carrier := map[string]string{"baggage": "vendor=1,ggo.tenant=stale"}
	p.Inject(ctx, carrier)
	got := carrier["baggage"]
	if !strings.Contains(got, "vendor=1") || !strings.Contains(got, "ggo.tenant=real") || strings.Contains(got, "stale") {
		t.Fatalf("unexpected baggage: %q", got)
	}
}

func TestOutboundHardening(t *testing.T) {
	c := outgoing(t, func(q *http.Request) (*http.Response, error) {
		if q.URL.Host == "err" {
			return nil, errors.New("dial tcp refused")
		}
		return reply(500), nil
	}, WithMaxAttempts(1))
	for _, host := range []string{"err", "five"} {
		for range 5 {
			r, _ := http.NewRequestWithContext(t.Context(), "GET", "http://"+host+"/", nil)
			if resp, _ := c.RoundTrip(r); resp != nil {
				resp.Body.Close()
			}
		}
		r, _ := http.NewRequestWithContext(t.Context(), "GET", "http://"+host+"/", nil)
		if _, err := c.RoundTrip(r); !errors.Is(err, ErrCircuitOpen) {
			t.Fatalf("%s expected ErrCircuitOpen, got %v", host, err)
		}
	}
	if _, err := c.RoundTrip(&http.Request{}); err == nil {
		t.Fatal("nil URL accepted")
	}
	var attempts int
	mc := outgoing(t, func(*http.Request) (*http.Response, error) {
		attempts++
		return reply(503), nil
	}, WithMaxAttempts(2), WithMaxRetryAfter(20*time.Millisecond))
	r := &http.Request{Method: "", Header: make(http.Header)}
	r.URL, _ = url.Parse("http://empty/")
	if resp, err := mc.RoundTrip(r); err != nil {
		t.Fatal(err)
	} else {
		resp.Body.Close()
	}
	if attempts != 2 {
		t.Fatalf("empty method attempts=%d, want 2", attempts)
	}
	// Panic during half-open probe must clear probing flag.
	var calls int
	pc := outgoing(t, func(*http.Request) (*http.Response, error) {
		calls++
		if calls == 6 {
			panic("probe boom")
		}
		return reply(500), nil
	}, WithMaxAttempts(1))
	for range 5 {
		resp, _ := pc.RoundTrip(mustReq(t, "http://panic/"))
		resp.Body.Close()
	}
	pc.mu.Lock()
	sVal := pc.services["panic"]
	pc.mu.Unlock()
	sVal.mu.Lock()
	sVal.openUntil = time.Now().Add(-time.Millisecond)
	sVal.mu.Unlock()
	func() {
		defer func() { _ = recover() }()
		_, _ = pc.RoundTrip(mustReq(t, "http://panic/"))
	}()
	sVal.mu.Lock()
	probing := sVal.probing
	sVal.mu.Unlock()
	if probing {
		t.Fatal("s.probing wedged after panic")
	}
	// Bounded services map under dynamic hosts.
	bc := outgoing(t, func(*http.Request) (*http.Response, error) { return reply(200), nil }, WithMaxAttempts(1))
	for i := range 1100 {
		resp, err := bc.RoundTrip(mustReq(t, "http://h"+strconv.Itoa(i)+"/"))
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
	}
	bc.mu.Lock()
	nSvc := len(bc.services)
	bc.mu.Unlock()
	if nSvc > maxServices {
		t.Fatalf("services map unbounded: %d", nSvc)
	}
}

func mustReq(t *testing.T, raw string) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), "GET", raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	return r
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
	d := &slowDiscovery{started: make(chan struct{}), release: make(chan struct{}), items: []spi.ServiceInstance{{ID: "a", Endpoints: []string{"grpc://a:1"}}}}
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
	// Resolver retries when next == nil.
	rd := &slowDiscovery{items: []spi.ServiceInstance{{ID: "b", Endpoints: []string{"grpc://b:2"}}}}
	rs := selector(t, WithDiscovery(rd))
	r, err := NewGRPCResolverBuilder(WithResolverSelector(rs))
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 1)
	var failed atomic.Int32
	if err := r.Subscribe(t.Context(), "svc", func(ns []Node) { got <- ns[0].Endpoint }, func(error) { failed.Add(1) }); err != nil {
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
	for range 10 {
		n, done, err := wrr.Pick(t.Context(), []Node{{Endpoint: "inf", Weight: math.Inf(1)}, {Endpoint: "nan", Weight: math.NaN()}})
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
	coldLat := p2c.scores["|cold"].latency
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
	nScores := len(p2c.scores)
	p2c.mu.Unlock()
	if nScores > 64 {
		t.Fatalf("departed endpoints not pruned: %d", nScores)
	}
}
