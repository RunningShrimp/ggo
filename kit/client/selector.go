// Package client provides discovery, balancing and outbound request budgets.
package client

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
)

type Node struct {
	Instance spi.ServiceInstance
	Endpoint string
	Weight   float64
	Metadata map[string]string
}
type DoneFunc func(time.Duration, error)
type Filter interface {
	Name() string
	Apply(context.Context, []Node) []Node
}
type filter struct {
	name, label string
	apply       func(context.Context, []Node) []Node
}

func (f filter) Name() string                               { return f.name }
func (f filter) Apply(ctx context.Context, n []Node) []Node { return f.apply(ctx, n) }
func NewFilter(name string, fn func(context.Context, []Node) []Node) Filter {
	return filter{name, "", fn}
}
func match(key, val string, read func(Node) string) Filter {
	return filter{key, val, func(_ context.Context, ns []Node) []Node {
		return slices.DeleteFunc(ns, func(n Node) bool {
			got := read(n)
			if key == "swimlane" {
				return got != val && !(got == "" && val == "base") && !(got == "base" && val == "")
			}
			return val != "" && got != val && !(key == "version" && strings.HasPrefix(got, val+"."))
		})
	}}
}
func FilterProtocol(v string) Filter {
	return match("protocol", v, func(n Node) string { s, _, _ := strings.Cut(n.Endpoint, "://"); return s })
}
func FilterVersion(v string) Filter {
	return match("version", v, func(n Node) string { return cmp.Or(n.Metadata["version"], n.Instance.Version) })
}
func FilterZone(v string) Filter {
	return match("zone", v, func(n Node) string { return cmp.Or(n.Metadata["zone"], n.Instance.Cluster) })
}
func FilterSwimlane(v string) Filter { return FilterCanary("swimlane", v) }
func FilterCanary(k, v string) Filter {
	return match(k, v, func(n Node) string { return n.Metadata[k] })
}

type FilterTrace struct {
	Stage         string
	Before, After int
}
type ErrNoMatchingInstances struct {
	Service         string
	TotalDiscovered int
	Stages          []FilterTrace
	ActiveLabels    map[string]string
}

func (e *ErrNoMatchingInstances) Error() string {
	return fmt.Sprintf("client: no match for %s (%d discovered, filters %v)", e.Service, e.TotalDiscovered, e.Stages)
}

type selectorCfg struct {
	disc     spi.Discovery
	bal      Balancer
	filters  []Filter
	timeout  time.Duration
	fallback string
	onError  func(error)
}
type SelectorOption func(*selectorCfg) error

func WithDiscovery(d spi.Discovery) SelectorOption {
	return contract.CheckedOption(!contract.IsNil(d), "client: invalid option", func(c *selectorCfg) { c.disc = d })
}
func WithBalancer(b Balancer) SelectorOption {
	return contract.CheckedOption(!contract.IsNil(b), "client: invalid option", func(c *selectorCfg) { c.bal = b })
}
func WithFilters(f ...Filter) SelectorOption {
	return contract.CheckedOption(!slices.ContainsFunc(f, func(v Filter) bool { return contract.IsNil(v) }), "client: invalid option", func(c *selectorCfg) { c.filters = append(c.filters, f...) })
}
func WithProtocol(v string) SelectorOption { return WithFilters(FilterProtocol(v)) }
func WithInitialTimeout(d time.Duration) SelectorOption {
	return contract.CheckedOption(d > 0, "client: invalid option", func(c *selectorCfg) { c.timeout = d })
}
func WithOnWatchError(f func(error)) SelectorOption {
	return contract.CheckedOption(f != nil, "client: invalid option", func(c *selectorCfg) { c.onError = f })
}
func WithSwimlaneFallback(l string) SelectorOption {
	return contract.CheckedOption(l == "base", "client: invalid option", func(c *selectorCfg) { c.fallback = l })
}

type Selector struct {
	selectorCfg
	ctx       context.Context
	cancel    context.CancelFunc
	cache     sync.Map
	mu        sync.Mutex
	wg        sync.WaitGroup
	fallbacks atomic.Uint64
}
type snapshot struct {
	items   []spi.ServiceInstance
	changed chan struct{}
}
type serviceState struct {
	once  sync.Once
	ready chan struct{}
	data  atomic.Pointer[snapshot]
	err   error
}

func NewSelector(opts ...SelectorOption) (*Selector, error) {
	s := &Selector{selectorCfg: selectorCfg{timeout: 3 * time.Second, bal: NewP2CBalancer()}}
	if err := contract.ApplyOptions(&s.selectorCfg, opts, "client: nil option"); err != nil {
		return nil, err
	}
	if s.disc == nil {
		return nil, errors.New("client: discovery required")
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return s, nil
}
func (s *Selector) Close() error { s.mu.Lock(); s.cancel(); s.mu.Unlock(); s.wg.Wait(); return nil }
func (s *Selector) start(f func()) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if e := s.ctx.Err(); e != nil {
		return e
	}
	s.wg.Go(f)
	return nil
}
func (st *serviceState) store(items []spi.ServiceInstance) {
	copyItems := slices.Clone(items)
	for i := range copyItems {
		v := &copyItems[i]
		v.Metadata = maps.Clone(v.Metadata)
		v.Endpoints = slices.Clone(v.Endpoints)
	}
	if old := st.data.Swap(&snapshot{copyItems, make(chan struct{})}); old != nil {
		close(old.changed)
	}
}
func (s *Selector) watch(st *serviceState, key string) {
	w, e := s.disc.Watch(s.ctx, key)
	if e == nil && !contract.IsNil(w) {
		stop := sync.OnceFunc(func() { _ = w.Stop() })
		defer stop()
		defer context.AfterFunc(s.ctx, stop)()
		for s.ctx.Err() == nil {
			rows, err := w.Next()
			if err != nil {
				e = err
				break
			}
			st.store(rows)
		}
	}
	if e != nil && s.ctx.Err() == nil {
		s.cache.CompareAndDelete(key, st)
		close(st.data.Load().changed)
		if s.onError != nil {
			s.onError(e)
		}
	}
}
func (s *Selector) load(ctx context.Context, key string) (*snapshot, error) {
	if e := cmp.Or(ctx.Err(), s.ctx.Err()); e != nil {
		return nil, e
	}
	v, ok := s.cache.Load(key)
	if !ok {
		v, _ = s.cache.LoadOrStore(key, &serviceState{ready: make(chan struct{})})
	}
	st := v.(*serviceState)
	st.once.Do(func() {
		if err := s.start(func() {
			first, cancel := context.WithTimeout(s.ctx, s.timeout)
			list, e := s.disc.Instances(first, key)
			cancel()
			if e != nil {
				st.err = e
				s.cache.CompareAndDelete(key, st)
				close(st.ready)
				return
			}
			st.store(list)
			close(st.ready)
			s.watch(st, key)
		}); err != nil {
			st.err = err
			s.cache.CompareAndDelete(key, st)
			close(st.ready)
		}
	})
	select {
	case <-st.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return st.data.Load(), st.err
}
func (s *Selector) resolve(ctx context.Context, key string, fs ...Filter) ([]Node, <-chan struct{}, error) {
	snap, e := s.load(ctx, key)
	if e != nil {
		return nil, nil, e
	}
	var ns []Node
	for _, item := range snap.items {
		item.Endpoints = slices.Clone(item.Endpoints)
		for _, ep := range item.Endpoints {
			item.Metadata = maps.Clone(item.Metadata)
			ns = append(ns, Node{item, ep, item.Weight, item.Metadata})
		}
	}
	d := &ErrNoMatchingInstances{Service: key, TotalDiscovered: len(snap.items), ActiveLabels: map[string]string{}}
	lane := SwimlaneFromContext(ctx)
	apply := func(f Filter) {
		n := len(ns)
		ns = f.Apply(ctx, ns)
		d.Stages = append(d.Stages, FilterTrace{f.Name(), n, len(ns)})
		if ff, ok := f.(filter); ok {
			d.ActiveLabels[f.Name()] = ff.label
		}
	}
	for _, f := range slices.Concat(s.filters, fs) {
		if ff, ok := f.(filter); ok && ff.name == "swimlane" {
			if lane == "" {
				lane = ff.label
			}
			continue
		}
		apply(f)
	}
	base := slices.Clone(ns)
	apply(FilterSwimlane(lane))
	if len(ns) == 0 && lane != "" && s.fallback != "" {
		ns = FilterSwimlane(s.fallback).Apply(ctx, base)
		if len(ns) > 0 {
			slog.WarnContext(ctx, "swimlane fallback", "service", key, "count", s.fallbacks.Add(1))
		}
	}
	if len(ns) == 0 {
		return nil, snap.changed, d
	}
	return ns, snap.changed, nil
}
func (s *Selector) Snapshot(ctx context.Context, key string) ([]Node, error) {
	ns, _, err := s.resolve(ctx, key)
	return ns, err
}
func (s *Selector) Select(ctx context.Context, key string, fs ...Filter) (Node, DoneFunc, error) {
	ns, _, e := s.resolve(ctx, key, fs...)
	if e != nil {
		return Node{}, nil, e
	}
	return s.bal.Pick(ctx, ns)
}
