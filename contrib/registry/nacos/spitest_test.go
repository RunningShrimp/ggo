package nacosregistry

import (
	"testing"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
	"github.com/nacos-group/nacos-sdk-go/v2/model"
	"github.com/nacos-group/nacos-sdk-go/v2/vo"
)

// Feed the exact SDK registration back through the Nacos discovery callback.
type loopbackNaming struct{ *fakeNamingClient }

func (n loopbackNaming) RegisterInstance(p vo.RegisterInstanceParam) (bool, error) {
	n.pushInstances([]model.Instance{{ServiceName: p.ServiceName, Ip: p.Ip, Port: p.Port, Metadata: p.Metadata, Healthy: p.Healthy, Enable: p.Enable, Weight: p.Weight}})
	return true, nil
}
func (n loopbackNaming) DeregisterInstance(p vo.DeregisterInstanceParam) (bool, error) {
	n.mu.Lock()
	matches := len(n.instances) == 1 && n.instances[0].ServiceName == p.ServiceName && n.instances[0].Ip == p.Ip && n.instances[0].Port == p.Port
	n.mu.Unlock()
	if matches {
		n.pushInstances(nil)
	}
	return matches, nil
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
