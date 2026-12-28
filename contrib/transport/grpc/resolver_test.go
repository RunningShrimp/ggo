package grpctransport

import (
	"context"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/client"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	pb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/resolver"
	"net"
	"net/url"
	"testing"
	"time"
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
		go func() {
			if err := s.Serve(ln); err != nil {
				t.Error(err)
			}
		}()
		t.Cleanup(s.Stop)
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
