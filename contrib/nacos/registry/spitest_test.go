package nacosregistry

import (
	"slices"
	"testing"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
	"github.com/nacos-group/nacos-sdk-go/v2/model"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
)

// Feed exact SDK registrations back through the Nacos discovery callback.
type loopbackNaming struct{ *fakeNamingClient }

func (n loopbackNaming) RegisterInstance(p vo.RegisterInstanceParam) (bool, error) {
	inst := model.Instance{
		ServiceName: p.ServiceName, Ip: p.Ip, Port: p.Port,
		Metadata: p.Metadata, Healthy: p.Healthy, Enable: p.Enable, Weight: p.Weight,
	}
	n.mu.Lock()
	n.instances = append(n.instances, inst)
	next := slices.Clone(n.instances)
	cb := n.subCB
	n.mu.Unlock()
	if cb != nil {
		cb(next, nil)
	}
	return true, nil
}

func (n loopbackNaming) DeregisterInstance(p vo.DeregisterInstanceParam) (bool, error) {
	n.mu.Lock()
	idx := slices.IndexFunc(n.instances, func(inst model.Instance) bool {
		return inst.ServiceName == p.ServiceName && inst.Ip == p.Ip && inst.Port == p.Port
	})
	if idx < 0 {
		n.mu.Unlock()
		return false, nil
	}
	n.instances = slices.Delete(n.instances, idx, idx+1)
	next := slices.Clone(n.instances)
	cb := n.subCB
	n.mu.Unlock()
	if cb != nil {
		cb(next, nil)
	}
	return true, nil
}

func TestRegistrySPI(t *testing.T) {
	newRegistry := func(t *testing.T) *Registry {
		r, err := New(withClient(loopbackNaming{&fakeNamingClient{}}))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	spitest.TestRegistryDiscovery(t, func(t *testing.T) (spi.Registry, spi.Discovery) {
		r := newRegistry(t)
		return r, r
	})
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component { return newRegistry(t) })
}
