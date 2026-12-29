package spitest_test

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

type staticConfig struct {
	snap spi.ConfigEvent
}

func (s staticConfig) Name() string { return "static" }

func (s staticConfig) Load(ctx context.Context) (spi.ConfigEvent, error) {
	if err := ctx.Err(); err != nil {
		return spi.ConfigEvent{}, err
	}
	return s.snap, nil
}

func (s staticConfig) Watch(context.Context) (<-chan spi.ConfigEvent, error) { return nil, nil }

type dynamicConfig struct {
	mu   sync.Mutex
	snap spi.ConfigEvent
	subs []chan spi.ConfigEvent
}

func (d *dynamicConfig) Name() string { return "dynamic" }

func (d *dynamicConfig) Load(ctx context.Context) (spi.ConfigEvent, error) {
	if err := ctx.Err(); err != nil {
		return spi.ConfigEvent{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.snap, nil
}

func (d *dynamicConfig) Watch(ctx context.Context) (<-chan spi.ConfigEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ch := make(chan spi.ConfigEvent, 4)
	d.mu.Lock()
	d.subs = append(d.subs, ch)
	d.mu.Unlock()
	context.AfterFunc(ctx, func() {
		d.mu.Lock()
		for i, s := range d.subs {
			if s == ch {
				d.subs = append(d.subs[:i], d.subs[i+1:]...)
				close(ch)
				break
			}
		}
		d.mu.Unlock()
	})
	return ch, nil
}

func (d *dynamicConfig) Push(ev spi.ConfigEvent) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.snap = ev
	for _, ch := range d.subs {
		ch <- ev
	}
	return nil
}

func TestConfigSourceStaticYAML(t *testing.T) {
	spitest.TestConfigSource(t, func(*testing.T) spi.ConfigSource {
		return staticConfig{snap: spi.ConfigEvent{Data: []byte("port: 8080\n"), Format: spi.FormatYAML}}
	})
}

func TestConfigSourceDynamicReload(t *testing.T) {
	spitest.TestConfigSource(t, func(*testing.T) spi.ConfigSource {
		return &dynamicConfig{snap: spi.ConfigEvent{Data: []byte("port: 8080\n"), Format: spi.FormatYAML}}
	})
	spitest.TestConfigSourceWatch(t, func(*testing.T) (spi.ConfigSource, func(spi.ConfigEvent) error) {
		d := &dynamicConfig{snap: spi.ConfigEvent{Data: []byte("port: 8080\n"), Format: spi.FormatYAML, Version: "v1"}}
		return d, d.Push
	})
}

type memWatch struct {
	ch   chan []spi.ServiceInstance
	done chan struct{}
	once sync.Once
}

func (w *memWatch) Next() ([]spi.ServiceInstance, error) {
	select {
	case snap, ok := <-w.ch:
		if !ok {
			return nil, context.Canceled
		}
		return snap, nil
	case <-w.done:
		return nil, context.Canceled
	}
}

func (w *memWatch) Stop() error {
	w.once.Do(func() { close(w.done) })
	return nil
}

type memRegistry struct {
	mu       sync.Mutex
	items    map[string][]spi.ServiceInstance
	watchers map[string][]*memWatch
}

func newMemRegistry() *memRegistry {
	return &memRegistry{
		items:    map[string][]spi.ServiceInstance{},
		watchers: map[string][]*memWatch{},
	}
}

func (r *memRegistry) broadcast(service string) {
	snap := append([]spi.ServiceInstance(nil), r.items[service]...)
	for _, w := range r.watchers[service] {
		select {
		case w.ch <- snap:
		case <-w.done:
		}
	}
}

func (r *memRegistry) Register(ctx context.Context, inst spi.ServiceInstance) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rows := r.items[inst.Name]
	replaced := false
	for i := range rows {
		if rows[i].ID == inst.ID {
			rows[i] = inst
			replaced = true
			break
		}
	}
	if !replaced {
		rows = append(rows, inst)
	}
	r.items[inst.Name] = rows
	r.broadcast(inst.Name)
	return nil
}

func (r *memRegistry) Deregister(ctx context.Context, inst spi.ServiceInstance) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	rows := r.items[inst.Name]
	kept := rows[:0]
	for _, item := range rows {
		if item.ID != inst.ID {
			kept = append(kept, item)
		}
	}
	if len(kept) == 0 {
		delete(r.items, inst.Name)
	} else {
		r.items[inst.Name] = kept
	}
	r.broadcast(inst.Name)
	return nil
}

func (r *memRegistry) Instances(ctx context.Context, service string) ([]spi.ServiceInstance, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]spi.ServiceInstance(nil), r.items[service]...), nil
}

func (r *memRegistry) Watch(ctx context.Context, service string) (spi.Watcher, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	w := &memWatch{ch: make(chan []spi.ServiceInstance, 8), done: make(chan struct{})}
	r.watchers[service] = append(r.watchers[service], w)
	return w, nil
}

func TestRegistryDiscoveryChecksIDAndWatchDeregister(t *testing.T) {
	spitest.TestRegistryDiscovery(t, func(*testing.T) (spi.Registry, spi.Discovery) {
		r := newMemRegistry()
		return r, r
	})
}

type memTxProbe struct {
	mu   sync.Mutex
	data map[string]bool
}

type memTxKey struct{}

type memTxState struct {
	writes []string
}

func newMemTx() (*memTxManager, *memTxProbe) {
	p := &memTxProbe{data: map[string]bool{}}
	return &memTxManager{probe: p}, p
}

type memTxManager struct {
	probe *memTxProbe
}

func (m *memTxManager) WithinTx(ctx context.Context, fn func(context.Context) error, opts ...spi.TxOption) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if fn == nil {
		return errors.New("nil callback")
	}
	var o spi.TxOptions
	for _, opt := range opts {
		if opt == nil {
			return errors.New("nil option")
		}
		if err := opt(&o); err != nil {
			return err
		}
	}
	if existing, ok := ctx.Value(memTxKey{}).(*memTxState); ok {
		if !o.Savepoint {
			return fn(ctx)
		}
		saved := len(existing.writes)
		panicked := true
		defer func() {
			if panicked {
				existing.writes = existing.writes[:saved]
			}
		}()
		err := fn(ctx)
		panicked = false
		if err != nil {
			existing.writes = existing.writes[:saved]
		}
		return err
	}
	st := &memTxState{}
	txCtx := context.WithValue(ctx, memTxKey{}, st)
	if err := fn(txCtx); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	m.probe.mu.Lock()
	for _, k := range st.writes {
		m.probe.data[k] = true
	}
	m.probe.mu.Unlock()
	return nil
}

func (p *memTxProbe) Insert(ctx context.Context, key string) error {
	st, ok := ctx.Value(memTxKey{}).(*memTxState)
	if !ok {
		return errors.New("no tx")
	}
	st.writes = append(st.writes, key)
	return nil
}

func (p *memTxProbe) Exists(_ context.Context, key string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.data[key], nil
}

func TestTxManagerContract(t *testing.T) {
	spitest.TestTxManager(t, func(*testing.T) (spi.TxManager, spitest.TxProbe) {
		return newMemTx()
	})
}

type memBucket struct {
	tokens float64
	last   time.Time
}

type memLimiter struct {
	mu      sync.Mutex
	burst   float64
	perSec  float64
	buckets map[string]*memBucket
}

func newMemLimiter(burst int, refillEvery time.Duration) *memLimiter {
	return &memLimiter{
		burst:   float64(burst),
		perSec:  float64(time.Second) / float64(refillEvery),
		buckets: map[string]*memBucket{},
	}
}

func (l *memLimiter) Allow(ctx context.Context, key string) (bool, time.Duration, error) {
	if err := ctx.Err(); err != nil {
		return false, 0, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	b := l.buckets[key]
	if b == nil {
		b = &memBucket{tokens: l.burst, last: now}
		l.buckets[key] = b
	}
	elapsed := now.Sub(b.last).Seconds()
	b.tokens = min(l.burst, b.tokens+elapsed*l.perSec)
	b.last = now
	if b.tokens >= 1 {
		b.tokens--
		return true, 0, nil
	}
	wait := time.Duration(((1 - b.tokens) / l.perSec) * float64(time.Second))
	return false, max(wait, time.Millisecond), nil
}

func TestLimiterContractAndRefill(t *testing.T) {
	spitest.TestLimiter(t, func(*testing.T) spi.Limiter {
		return newMemLimiter(2, 20*time.Millisecond)
	})
	spitest.TestLimiterRefill(t, func(*testing.T) spi.Limiter {
		return newMemLimiter(2, 20*time.Millisecond)
	})
}

type memTransport struct {
	mu       sync.Mutex
	started  bool
	stopped  bool
	drainCh  chan struct{}
	drainSet bool
}

func newMemTransport() *memTransport {
	return &memTransport{drainCh: make(chan struct{})}
}

func (m *memTransport) Name() string             { return "mem-transport" }
func (m *memTransport) Role() host.TransportRole { return host.RoleEntry }

func (m *memTransport) OnStart(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	m.started = true
	m.mu.Unlock()
	return nil
}

func (m *memTransport) OnStop(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	m.stopped = true
	m.mu.Unlock()
	return nil
}

func (m *memTransport) Health(ctx context.Context) error { return ctx.Err() }

func (m *memTransport) Bind(ctx context.Context) (host.EndpointAddr, error) {
	return host.EndpointAddr{Addr: "127.0.0.1:0"}, ctx.Err()
}

func (m *memTransport) Serve(ctx context.Context) error {
	select {
	case <-m.drainCh:
		return nil
	case <-ctx.Done():
		return nil
	}
}

func (m *memTransport) Drain(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	if !m.drainSet {
		m.drainSet = true
		close(m.drainCh)
	}
	m.mu.Unlock()
	return nil
}

func TestComponentLifecycleContract(t *testing.T) {
	spitest.TestComponentLifecycle(t, func(*testing.T) host.Component {
		return newMemTransport()
	})
}
