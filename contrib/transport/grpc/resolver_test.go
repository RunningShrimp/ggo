package grpctransport

import (
	"context"
	"errors"
	"net"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/client"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	pb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/resolver"
	"google.golang.org/grpc/serviceconfig"
)

type resolverDiscovery struct {
	first   []spi.ServiceInstance
	updates chan []spi.ServiceInstance
	stop    chan struct{}
}

func (d *resolverDiscovery) Instances(context.Context, string) ([]spi.ServiceInstance, error) {
	return d.first, nil
}
func (d *resolverDiscovery) Watch(context.Context, string) (spi.Watcher, error) { return d, nil }
func (d *resolverDiscovery) Next() ([]spi.ServiceInstance, error) {
	select {
	case n := <-d.updates:
		return n, nil
	case <-d.stop:
		return nil, context.Canceled
	}
}
func (d *resolverDiscovery) Stop() error { close(d.stop); return nil }
func TestGRPCResolverAdapterIntegration(t *testing.T) {
	serve := func(status pb.HealthCheckResponse_ServingStatus) []spi.ServiceInstance {
		ln, e := net.Listen("tcp", "127.0.0.1:0")
		if e != nil {
			t.Fatal(e)
		}
		s := grpc.NewServer()
		h := health.NewServer()
		h.SetServingStatus("", status)
		pb.RegisterHealthServer(s, h)
		var wg sync.WaitGroup
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("grpc serve panic: %v", r)
				}
			}()
			if err := s.Serve(ln); err != nil {
				t.Error(err)
			}
		})
		t.Cleanup(func() {
			s.Stop()
			wg.Wait()
		})
		return []spi.ServiceInstance{{Endpoints: []string{"http://127.0.0.1:1", "grpc://" + ln.Addr().String()}, Metadata: map[string]string{"zone": "west"}}}
	}
	disc := &resolverDiscovery{serve(pb.HealthCheckResponse_SERVING), make(chan []spi.ServiceInstance, 1), make(chan struct{})}
	sel, e := client.NewSelector(client.WithDiscovery(disc))
	if e != nil {
		t.Fatal(e)
	}
	defer sel.Close()
	b, e := client.NewGRPCResolverBuilder(client.WithResolverSelector(sel))
	if e != nil {
		t.Fatal(e)
	}
	conn, e := grpc.NewClient("ggo:///orders", grpc.WithResolvers(NewResolverBuilder(b)), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if e != nil {
		t.Fatal(e)
	}
	defer conn.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	check := func(want pb.HealthCheckResponse_ServingStatus) {
		for {
			resp, e := pb.NewHealthClient(conn).Check(ctx, &pb.HealthCheckRequest{}, grpc.WaitForReady(true))
			if e != nil {
				t.Fatal(e)
			}
			if resp.GetStatus() == want {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	check(pb.HealthCheckResponse_SERVING)
	disc.updates <- serve(pb.HealthCheckResponse_NOT_SERVING)
	check(pb.HealthCheckResponse_NOT_SERVING)
}

func TestGRPCResolverBuilderNilReturnsError(t *testing.T) {
	b := NewResolverBuilder(nil)
	if _, err := b.Build(resolverTarget("orders"), nil, resolver.BuildOptions{}); err == nil {
		t.Fatal("expected error when GRPCResolverBuilder is nil")
	}
}

func resolverTarget(endpoint string) resolver.Target {
	return resolver.Target{URL: url.URL{Scheme: "ggo", Path: "/" + endpoint}}
}

type captureClientConn struct {
	mu     sync.Mutex
	states []resolver.State
	errs   []error
}

func (c *captureClientConn) UpdateState(s resolver.State) error {
	c.mu.Lock()
	c.states = append(c.states, s)
	c.mu.Unlock()
	return nil
}

func (c *captureClientConn) ReportError(err error) {
	c.mu.Lock()
	c.errs = append(c.errs, err)
	c.mu.Unlock()
}

func (c *captureClientConn) NewAddress([]resolver.Address)                        {}
func (c *captureClientConn) NewServiceConfig(string)                              {}
func (c *captureClientConn) ParseServiceConfig(string) *serviceconfig.ParseResult { return nil }

type errWatcher struct {
	err  error
	once sync.Once
	done chan struct{}
}

func (w *errWatcher) Next() ([]spi.ServiceInstance, error) {
	var send bool
	w.once.Do(func() { send = true })
	if send {
		return nil, w.err
	}
	<-w.done
	return nil, context.Canceled
}

func (w *errWatcher) Stop() error {
	select {
	case <-w.done:
	default:
		close(w.done)
	}
	return nil
}

type mixedDiscovery struct {
	first   []spi.ServiceInstance
	watchEr error
}

func (d *mixedDiscovery) Instances(context.Context, string) ([]spi.ServiceInstance, error) {
	return d.first, nil
}

func (d *mixedDiscovery) Watch(context.Context, string) (spi.Watcher, error) {
	return &errWatcher{err: d.watchEr, done: make(chan struct{})}, nil
}

func TestGRPCResolverSkipsInvalidEndpointAndPreservesStateOnWatchError(t *testing.T) {
	disc := &mixedDiscovery{
		first: []spi.ServiceInstance{
			{Endpoints: []string{"grpc://127.0.0.1:9001"}},
			{Endpoints: []string{"grpc://%zz-bad"}},
			{Endpoints: []string{"grpc://127.0.0.1:9002"}},
		},
		watchEr: errors.New("transient watch reset"),
	}
	sel, err := client.NewSelector(client.WithDiscovery(disc))
	if err != nil {
		t.Fatal(err)
	}
	defer sel.Close()
	b, err := client.NewGRPCResolverBuilder(client.WithResolverSelector(sel))
	if err != nil {
		t.Fatal(err)
	}
	cc := &captureClientConn{}
	r, err := NewResolverBuilder(b).Build(resolverTarget("orders"), cc, resolver.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		cc.mu.Lock()
		nStates := len(cc.states)
		cc.mu.Unlock()
		if nStates >= 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	cc.mu.Lock()
	defer cc.mu.Unlock()
	if len(cc.states) == 0 {
		t.Fatal("expected valid endpoints delivered despite one invalid endpoint")
	}
	for i, s := range cc.states {
		if len(s.Addresses) == 0 {
			t.Fatalf("state[%d] wiped healthy addresses on transient watch error: %+v", i, cc.states)
		}
	}
	if len(cc.states[0].Addresses) != 2 {
		t.Fatalf("expected 2 valid addresses, got %+v", cc.states[0].Addresses)
	}
}
