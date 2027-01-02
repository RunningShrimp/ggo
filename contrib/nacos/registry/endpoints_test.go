package nacosregistry

import (
	"errors"
	"slices"
	"testing"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/nacos-group/nacos-sdk-go/v2/model"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
)

func TestNacosRegistryMultiEndpointRegisterAndDeregister(t *testing.T) {
	inst := spi.ServiceInstance{
		Name: "orders", Group: "apps", Cluster: "blue", Ephemeral: true,
		Endpoints: []string{"grpc://10.0.0.1:9090", "http://10.0.0.1:8080"},
		Metadata:  map[string]string{"endpoint.grpc.zone": "a"},
	}
	fc := &fakeNamingClient{regOK: true, deregOK: true}
	r, err := New(WithClient(fc))
	if err != nil {
		t.Fatal(err)
	}
	if err = r.Register(t.Context(), inst); err != nil {
		t.Fatal(err)
	}
	if len(fc.registered) != 1 {
		t.Fatalf("want a single HTTP instance, got %+v", fc.registered)
	}
	p := fc.registered[0]
	if p.ServiceName != inst.Name || p.Port != 8080 || p.Metadata["protocol"] != "http" || p.Metadata["grpc.port"] != "9090" || p.Metadata["ggo.endpoints"] != "grpc://10.0.0.1:9090,http://10.0.0.1:8080" || p.Metadata["endpoint.grpc.zone"] != "a" {
		t.Fatalf("wrong primary endpoint or metadata: %+v", p)
	}
	if len(inst.Metadata) != 1 || inst.Endpoints[0] != "grpc://10.0.0.1:9090" {
		t.Fatal("input was mutated")
	}
	fc.instances = []model.Instance{{Ip: p.Ip, Port: p.Port, Metadata: p.Metadata, Healthy: true, Enable: true, Weight: 1}}
	got, err := r.Instances(t.Context(), inst.Name)
	if err != nil || len(got) != 1 || !slices.Equal(got[0].Endpoints, inst.Endpoints) {
		t.Fatalf("discovery lost endpoints: %+v, err %v", got, err)
	}
	if err = r.Deregister(t.Context(), inst); err != nil {
		t.Fatal(err)
	}
	if len(fc.deregistered) != 1 || fc.deregistered[0].Port != p.Port || fc.deregistered[0].ServiceName != inst.Name {
		t.Fatalf("wrong deregistration: %+v", fc.deregistered)
	}
}

func TestNacosRegistryRejectsConflictsBeforeWriting(t *testing.T) {
	for _, second := range []string{"grpc://127.0.0.1:8080", "grpc://[::ffff:127.0.0.1]:8080", "grpc://127.0.0.1:65536", "bad", "grpc://127.0.0.1:0", "grpc://:9000", "grpc://u:p@host:9090", "grpc://host:9090,invalid", "grpc://bad:host:9090"} {
		t.Run(second, func(t *testing.T) {
			fc := &fakeNamingClient{regOK: true}
			reg, err := New(WithClient(fc))
			if err != nil {
				t.Fatal(err)
			}
			inst := spi.ServiceInstance{Name: "svc", Endpoints: []string{"http://127.0.0.1:8080", second}}
			if reg.Register(t.Context(), inst) == nil || len(fc.registered) != 0 {
				t.Errorf("invalid endpoint accepted: %+v", fc.registered)
			}
		})
	}
}

type failNamingClient struct {
	*fakeNamingClient
	failAt int
}

func (f *failNamingClient) RegisterInstance(p vo.RegisterInstanceParam) (bool, error) {
	if len(f.registered)+1 == f.failAt {
		return false, f.regErr
	}
	_, _ = f.fakeNamingClient.RegisterInstance(p)
	return true, nil
}

func TestNacosRegistryRollbackOnPartialFailure(t *testing.T) {
	regErr, cleanupErr := errors.New("registration failed"), errors.New("deregistration failed")
	fc := &failNamingClient{fakeNamingClient: &fakeNamingClient{regErr: regErr, deregErr: cleanupErr}, failAt: 3}
	reg, err := New(WithClient(fc), WithRegisterPerProtocolService(true))
	if err != nil {
		t.Fatal(err)
	}
	inst := spi.ServiceInstance{Name: "svc", Endpoints: []string{"http://127.0.0.1:8080", "grpc://127.0.0.1:9090", "https://127.0.0.1:8443"}}
	err = reg.Register(t.Context(), inst)
	if !errors.Is(err, regErr) || !errors.Is(err, cleanupErr) {
		t.Fatalf("lost rollback or register error: %v", err)
	}
	if len(fc.deregistered) != 2 || fc.deregistered[0].ServiceName != "svc-grpc" || fc.deregistered[1].ServiceName != "svc-http" {
		t.Fatalf("expected reverse rollback: %+v", fc.deregistered)
	}
}

func TestNacosRegistryRegisterPerProtocolService(t *testing.T) {
	fc := &fakeNamingClient{regOK: true, deregErr: errors.New("deregistration failed")}
	reg, err := New(WithClient(fc), WithRegisterPerProtocolService(true))
	if err != nil {
		t.Fatal(err)
	}
	inst := spi.ServiceInstance{Name: "svc", Group: "g", Cluster: "c", Ephemeral: true, Endpoints: []string{"http://[::1]:8080", "grpc://[::1]:9090"}}
	if err = reg.Register(t.Context(), inst); err != nil {
		t.Fatal(err)
	}
	if len(fc.registered) != 2 {
		t.Fatalf("only registered %+v", fc.registered)
	}
	err = reg.Deregister(t.Context(), inst)
	if !errors.Is(err, fc.deregErr) || len(fc.deregistered) != 2 {
		t.Fatalf("cleanup: %v, calls %+v", err, fc.deregistered)
	}
	for i, proto := range []string{"http", "grpc"} {
		p, d := fc.registered[i], fc.deregistered[i]
		if p.Ip != "::1" || p.ServiceName != "svc-"+proto || p.Metadata["protocol"] != proto || p.Port != []uint64{8080, 9090}[i] || d.Ip != p.Ip || d.Port != p.Port || d.ServiceName != p.ServiceName || d.Cluster != "c" || d.GroupName != "g" || !d.Ephemeral {
			t.Fatalf("register/deregister mismatch: %+v / %+v", p, d)
		}
	}
}

func TestNacosRegistryRollbackOnFalse(t *testing.T) {
	fc := &failNamingClient{fakeNamingClient: &fakeNamingClient{deregOK: true}, failAt: 2}
	reg, err := New(WithClient(fc), WithRegisterPerProtocolService(true))
	if err != nil {
		t.Fatal(err)
	}
	inst := spi.ServiceInstance{Name: "svc", Endpoints: []string{"http://127.0.0.1:8080", "grpc://127.0.0.1:9090"}}
	if err = reg.Register(t.Context(), inst); err == nil || len(fc.deregistered) != 1 || fc.deregistered[0].Port != 8080 {
		t.Fatalf("rollback: %v %+v", err, fc.deregistered)
	}
}

func TestNacosRegistryBareEndpointRetainsExplicitProtocol(t *testing.T) {
	fc := &fakeNamingClient{regOK: true}
	reg, err := New(WithClient(fc))
	if err != nil {
		t.Fatal(err)
	}
	inst := spi.ServiceInstance{Name: "svc", Endpoints: []string{"[::1]:9090"}, Metadata: map[string]string{"protocol": "grpc"}}
	if err = reg.Register(t.Context(), inst); err != nil {
		t.Fatal(err)
	}
	if len(fc.registered) != 1 || fc.registered[0].Metadata["protocol"] != "grpc" || fc.registered[0].Metadata["ggo.endpoints"] != "grpc://[::1]:9090" {
		t.Fatalf("lost protocol: %+v", fc.registered)
	}
}
