package spitest_test

import (
	"context"
	"sync"
	"testing"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

type staticConfig struct {
	snap spi.ConfigEvent
}

func (s staticConfig) Name() string                                          { return "static" }
func (s staticConfig) Load(context.Context) (spi.ConfigEvent, error)         { return s.snap, nil }
func (s staticConfig) Watch(context.Context) (<-chan spi.ConfigEvent, error) { return nil, nil }

func TestConfigSourceStaticYAML(t *testing.T) {
	spitest.TestConfigSource(t, func(*testing.T) spi.ConfigSource {
		return staticConfig{snap: spi.ConfigEvent{Data: []byte("port: 8080\n"), Format: spi.FormatYAML}}
	})
}

type memWatch struct {
	ch   chan []spi.ServiceInstance
	once sync.Once
}

func (w *memWatch) Next() ([]spi.ServiceInstance, error) {
	snap, ok := <-w.ch
	if !ok {
		return nil, context.Canceled
	}
	return snap, nil
}
func (w *memWatch) Stop() error {
	w.once.Do(func() { close(w.ch) })
	return nil
}

type memRegistry struct {
	mu       sync.Mutex
	items    []spi.ServiceInstance
	watchers []*memWatch
}

func (r *memRegistry) broadcast() {
	snap := append([]spi.ServiceInstance(nil), r.items...)
	for _, w := range r.watchers {
		w.ch <- snap
	}
}
func (r *memRegistry) Register(_ context.Context, inst spi.ServiceInstance) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items = append(r.items, inst)
	r.broadcast()
	return nil
}
func (r *memRegistry) Deregister(_ context.Context, inst spi.ServiceInstance) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.items = nil
	r.broadcast()
	return nil
}
func (r *memRegistry) Instances(context.Context, string) ([]spi.ServiceInstance, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]spi.ServiceInstance(nil), r.items...), nil
}
func (r *memRegistry) Watch(context.Context, string) (spi.Watcher, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	w := &memWatch{ch: make(chan []spi.ServiceInstance, 4)}
	r.watchers = append(r.watchers, w)
	return w, nil
}

func TestRegistryDiscoveryChecksIDAndWatchDeregister(t *testing.T) {
	spitest.TestRegistryDiscovery(t, func(*testing.T) (spi.Registry, spi.Discovery) {
		r := &memRegistry{}
		return r, r
	})
}
