// Package client provides service discovery, load balancing, gRPC resolution, and context propagation.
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

const (
	defaultMaxServices  = 1024
	fallbackLogInterval = 10 * time.Second
)

// Node represents a single selectable endpoint belonging to a discovered service instance.
type Node struct {
	Instance spi.ServiceInstance
	Endpoint string
	Weight   float64
	Metadata map[string]string
}

// DoneFunc reports the elapsed duration and error of a selected call back to the balancer.
type DoneFunc func(time.Duration, error)

// Filter narrows candidate nodes during service selection.
type Filter interface {
	Name() string
	Apply(context.Context, []Node) []Node
}

type filter struct {
	name  string
	label string
	apply func(context.Context, []Node) []Node
}

type swimlaneFilter struct {
	filter
}

func (f filter) Name() string { return f.name }

func (f filter) Apply(ctx context.Context, n []Node) []Node {
	if f.apply == nil {
		return n
	}
	return f.apply(ctx, n)
}

// NewFilter creates a custom named Filter using fn.
func NewFilter(name string, fn func(context.Context, []Node) []Node) Filter {
	return filter{name: name, apply: fn}
}

func match(key, val string, read func(Node) string) filter {
	return filter{
		name:  key,
		label: val,
		apply: func(_ context.Context, ns []Node) []Node {
			return slices.DeleteFunc(ns, func(n Node) bool {
				got := read(n)
				if key == "swimlane" {
					return got != val && !(got == "" && val == "base") && !(got == "base" && val == "")
				}
				return val != "" && got != val && !(key == "version" && strings.HasPrefix(got, val+"."))
			})
		},
	}
}

func filterLabel(f Filter) (string, bool) {
	switch ff := f.(type) {
	case swimlaneFilter:
		return ff.label, true
	case filter:
		return ff.label, true
	default:
		return "", false
	}
}

// FilterProtocol keeps nodes whose endpoint URL scheme matches v.
func FilterProtocol(v string) Filter {
	return match("protocol", v, func(n Node) string {
		s, _, _ := strings.Cut(n.Endpoint, "://")
		return s
	})
}

// FilterVersion keeps nodes matching version v or a sub-version prefix (e.g. "1" matches "1.2").
func FilterVersion(v string) Filter {
	return match("version", v, func(n Node) string {
		return cmp.Or(n.Metadata["version"], n.Instance.Version)
	})
}

// FilterZone keeps nodes whose zone metadata or cluster matches v.
func FilterZone(v string) Filter {
	return match("zone", v, func(n Node) string {
		return cmp.Or(n.Metadata["zone"], n.Instance.Cluster)
	})
}

// FilterSwimlane keeps nodes in swimlane v. Empty and "base" are treated as equivalent.
func FilterSwimlane(v string) Filter {
	return swimlaneFilter{filter: match("swimlane", v, func(n Node) string {
		return n.Metadata["swimlane"]
	})}
}

// FilterCanary keeps nodes whose metadata[k] matches v.
func FilterCanary(k, v string) Filter {
	return match(k, v, func(n Node) string {
		return n.Metadata[k]
	})
}

// FilterTrace records candidate counts before and after a filter stage.
type FilterTrace struct {
	Stage  string
	Before int
	After  int
}

// ErrNoMatchingInstances reports that discovery returned instances but none survived filtering.
type ErrNoMatchingInstances struct {
	Service         string
	TotalDiscovered int
	Stages          []FilterTrace
	ActiveLabels    map[string]string
}

// Error formats the no-matching-instances diagnostic summary.
func (e *ErrNoMatchingInstances) Error() string {
	return fmt.Sprintf("client: no match for %s (%d discovered, filters %v)", e.Service, e.TotalDiscovered, e.Stages)
}

type selectorCfg struct {
	disc        spi.Discovery
	bal         Balancer
	filters     []Filter
	timeout     time.Duration
	maxServices int
	fallback    string
	onError     func(error)
	logger      *slog.Logger
}

// SelectorOption configures a Selector.
type SelectorOption func(*selectorCfg) error

// WithDiscovery configures the backing service discovery implementation.
func WithDiscovery(d spi.Discovery) SelectorOption {
	return contract.CheckedOption(!contract.IsNil(d), "client: invalid option", func(c *selectorCfg) { c.disc = d })
}

// WithBalancer configures the load balancer used by Select.
func WithBalancer(b Balancer) SelectorOption {
	return contract.CheckedOption(!contract.IsNil(b), "client: invalid option", func(c *selectorCfg) { c.bal = b })
}

// WithFilters appends default filters applied during selection and resolution.
func WithFilters(f ...Filter) SelectorOption {
	ok := !slices.ContainsFunc(f, func(v Filter) bool { return contract.IsNil(v) })
	return contract.CheckedOption(ok, "client: invalid option", func(c *selectorCfg) {
		c.filters = append(c.filters, f...)
	})
}

// WithProtocol appends a FilterProtocol default filter for v.
func WithProtocol(v string) SelectorOption { return WithFilters(FilterProtocol(v)) }

// WithInitialTimeout configures the timeout for the initial Instances discovery call.
func WithInitialTimeout(d time.Duration) SelectorOption {
	return contract.CheckedOption(d > 0, "client: invalid option", func(c *selectorCfg) { c.timeout = d })
}

// WithMaxServices bounds the number of cached service watches maintained by the Selector.
func WithMaxServices(n int) SelectorOption {
	return contract.CheckedOption(n > 0, "client: invalid option", func(c *selectorCfg) { c.maxServices = n })
}

// WithOnWatchError registers a callback invoked when a discovery watch terminates with an error.
func WithOnWatchError(f func(error)) SelectorOption {
	return contract.CheckedOption(f != nil, "client: invalid option", func(c *selectorCfg) { c.onError = f })
}

// WithSwimlaneFallback enables fallback to the "base" swimlane when a lane has no matches.
func WithSwimlaneFallback(l string) SelectorOption {
	return contract.CheckedOption(l == "base", "client: invalid option", func(c *selectorCfg) { c.fallback = l })
}

// WithLogger configures the logger used for rate-limited swimlane fallback warnings.
func WithLogger(l *slog.Logger) SelectorOption {
	return contract.CheckedOption(l != nil, "client: invalid option", func(c *selectorCfg) { c.logger = l })
}

// Selector caches service discovery snapshots, filters candidates, and selects nodes.
type Selector struct {
	selectorCfg
	ctx             context.Context
	cancel          context.CancelFunc
	cacheMu         sync.RWMutex
	cache           map[string]*serviceState
	pinned          map[string]int
	mu              sync.Mutex
	wg              sync.WaitGroup
	fallbacks       atomic.Uint64
	lastFallbackLog atomic.Int64
}

type snapshot struct {
	items   []spi.ServiceInstance
	changed chan struct{}
	failed  atomic.Bool
}

type serviceState struct {
	once       sync.Once
	ready      chan struct{}
	data       atomic.Pointer[snapshot]
	err        error
	lastAccess atomic.Int64
	watchCtx   context.Context
	cancel     context.CancelFunc
}

// NewSelector constructs a validated Selector.
func NewSelector(opts ...SelectorOption) (*Selector, error) {
	s := &Selector{
		selectorCfg: selectorCfg{
			timeout:     3 * time.Second,
			bal:         NewP2CBalancer(),
			maxServices: defaultMaxServices,
		},
		cache:  make(map[string]*serviceState),
		pinned: make(map[string]int),
	}
	if err := contract.ApplyOptions(&s.selectorCfg, opts, "client: nil option"); err != nil {
		return nil, err
	}
	if s.disc == nil {
		return nil, errors.New("client: discovery required")
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return s, nil
}

// Close cancels all watches and waits for background goroutines to exit.
func (s *Selector) Close() error {
	s.mu.Lock()
	s.cancel()
	s.mu.Unlock()
	s.wg.Wait()
	return nil
}

func (s *Selector) start(f func()) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.ctx.Err(); err != nil {
		return err
	}
	s.wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				logger := s.logger
				if logger == nil {
					logger = slog.Default()
				}
				logger.ErrorContext(s.ctx, "client: background goroutine panic", "panic", r)
			}
		}()
		f()
	})
	return nil
}

func (s *Selector) pin(key string) func() {
	s.cacheMu.Lock()
	s.pinned[key]++
	s.cacheMu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			s.cacheMu.Lock()
			if s.pinned[key] <= 1 {
				delete(s.pinned, key)
			} else {
				s.pinned[key]--
			}
			s.cacheMu.Unlock()
		})
	}
}

func (s *Selector) evictVictimLocked() context.CancelFunc {
	pick := func(allowPinned, requireReady bool) (string, *serviceState, bool) {
		var victimKey string
		var victim *serviceState
		var oldest int64
		for k, st := range s.cache {
			if !allowPinned && s.pinned[k] > 0 {
				continue
			}
			if requireReady {
				select {
				case <-st.ready:
				default:
					continue
				}
			}
			ts := st.lastAccess.Load()
			if victim == nil || ts < oldest {
				victimKey, victim, oldest = k, st, ts
			}
		}
		return victimKey, victim, victim != nil
	}
	key, victim, ok := pick(false, true)
	if !ok {
		key, victim, ok = pick(false, false)
	}
	if !ok {
		return nil
	}
	delete(s.cache, key)
	return victim.cancel
}

func (s *Selector) deleteIfCurrent(key string, st *serviceState) {
	s.cacheMu.Lock()
	if s.cache[key] == st {
		delete(s.cache, key)
	}
	s.cacheMu.Unlock()
}

func (st *serviceState) store(items []spi.ServiceInstance) {
	copyItems := slices.Clone(items)
	for i := range copyItems {
		v := &copyItems[i]
		v.Metadata = maps.Clone(v.Metadata)
		v.Endpoints = slices.Clone(v.Endpoints)
	}
	if old := st.data.Swap(&snapshot{items: copyItems, changed: make(chan struct{})}); old != nil {
		close(old.changed)
	}
}

func (s *Selector) watch(st *serviceState, key string, watchCtx context.Context) {
	w, e := s.disc.Watch(watchCtx, key)
	// (nil, nil) indicates discovery does not support watching; keep initial snapshot.
	if e == nil && contract.IsNil(w) {
		return
	}
	if e == nil {
		stop := sync.OnceFunc(func() { _ = w.Stop() })
		defer stop()
		defer context.AfterFunc(watchCtx, stop)()
		for watchCtx.Err() == nil {
			rows, err := w.Next()
			if err != nil {
				e = err
				break
			}
			st.store(rows)
		}
	}
	if s.ctx.Err() != nil {
		return
	}
	s.deleteIfCurrent(key, st)
	if cur := st.data.Load(); cur != nil {
		cur.failed.Store(true)
		close(cur.changed)
	}
	if e != nil && watchCtx.Err() == nil && s.onError != nil {
		s.onError(e)
	}
}

func (s *Selector) load(ctx context.Context, key string) (*snapshot, error) {
	if err := cmp.Or(ctx.Err(), s.ctx.Err()); err != nil {
		return nil, err
	}
	now := time.Now().UnixNano()
	s.cacheMu.RLock()
	st := s.cache[key]
	if st != nil {
		st.lastAccess.Store(now)
	}
	s.cacheMu.RUnlock()

	if st == nil {
		var victimCancel context.CancelFunc
		s.cacheMu.Lock()
		st = s.cache[key]
		if st == nil {
			if len(s.cache) >= s.maxServices {
				victimCancel = s.evictVictimLocked()
			}
			watchCtx, watchCancel := context.WithCancel(s.ctx)
			st = &serviceState{
				ready:    make(chan struct{}),
				watchCtx: watchCtx,
				cancel:   watchCancel,
			}
			s.cache[key] = st
		}
		st.lastAccess.Store(now)
		s.cacheMu.Unlock()
		if victimCancel != nil {
			victimCancel()
		}
	}

	st.once.Do(func() {
		closeReady := sync.OnceFunc(func() { close(st.ready) })
		if err := s.start(func() {
			var readyClosed bool
			defer st.cancel()
			defer closeReady()
			defer func() {
				if r := recover(); r != nil {
					if !readyClosed {
						st.err = fmt.Errorf("client: discovery panic: %v", r)
					}
					s.deleteIfCurrent(key, st)
					panic(r)
				}
			}()
			first, cancel := context.WithTimeout(st.watchCtx, s.timeout)
			list, e := s.disc.Instances(first, key)
			cancel()
			if e != nil {
				st.err = e
				s.deleteIfCurrent(key, st)
				readyClosed = true
				closeReady()
				return
			}
			st.store(list)
			readyClosed = true
			closeReady()
			if st.watchCtx.Err() == nil {
				s.watch(st, key, st.watchCtx)
			}
		}); err != nil {
			st.err = err
			st.cancel()
			s.deleteIfCurrent(key, st)
			closeReady()
		}
	})

	select {
	case <-st.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return st.data.Load(), st.err
}

func (s *Selector) logFallback(ctx context.Context, key string, count uint64) {
	now := time.Now().UnixNano()
	prev := s.lastFallbackLog.Load()
	if now-prev < int64(fallbackLogInterval) || !s.lastFallbackLog.CompareAndSwap(prev, now) {
		return
	}
	logger := s.logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.WarnContext(ctx, "swimlane fallback", "service", key, "count", count)
}

func (s *Selector) resolveSnap(ctx context.Context, key string, fs ...Filter) ([]Node, *snapshot, error) {
	snap, e := s.load(ctx, key)
	if e != nil {
		return nil, nil, e
	}
	if snap == nil {
		return nil, nil, errors.New("client: empty discovery snapshot")
	}
	var ns []Node
	for _, item := range snap.items {
		for _, ep := range item.Endpoints {
			copied := item
			copied.Endpoints = slices.Clone(item.Endpoints)
			copied.Metadata = maps.Clone(item.Metadata)
			ns = append(ns, Node{
				Instance: copied,
				Endpoint: ep,
				Weight:   copied.Weight,
				Metadata: copied.Metadata,
			})
		}
	}
	d := &ErrNoMatchingInstances{
		Service:         key,
		TotalDiscovered: len(snap.items),
		ActiveLabels:    map[string]string{},
	}
	var defaultLane, callLane string
	var hasCallLane bool
	apply := func(f Filter) {
		n := len(ns)
		ns = f.Apply(ctx, ns)
		d.Stages = append(d.Stages, FilterTrace{Stage: f.Name(), Before: n, After: len(ns)})
		if label, ok := filterLabel(f); ok {
			d.ActiveLabels[f.Name()] = label
		}
	}
	for _, f := range s.filters {
		if sf, ok := f.(swimlaneFilter); ok {
			defaultLane = sf.label
			continue
		}
		apply(f)
	}
	for _, f := range fs {
		if sf, ok := f.(swimlaneFilter); ok {
			callLane, hasCallLane = sf.label, true
			continue
		}
		apply(f)
	}
	lane := defaultLane
	if ctxLane := SwimlaneFromContext(ctx); ctxLane != "" {
		lane = ctxLane
	}
	if hasCallLane {
		lane = callLane
	}
	base := slices.Clone(ns)
	apply(FilterSwimlane(lane))
	if len(ns) == 0 && lane != "" && s.fallback != "" {
		ns = FilterSwimlane(s.fallback).Apply(ctx, base)
		if len(ns) > 0 {
			s.logFallback(ctx, key, s.fallbacks.Add(1))
		}
	}
	if len(ns) == 0 {
		return nil, snap, d
	}
	return ns, snap, nil
}

// Snapshot returns cloned candidate nodes matching the selector's default filters.
func (s *Selector) Snapshot(ctx context.Context, key string) ([]Node, error) {
	ns, _, err := s.resolveSnap(ctx, key)
	return ns, err
}

// Select resolves candidate nodes for key and picks one using the configured Balancer.
func (s *Selector) Select(ctx context.Context, key string, fs ...Filter) (Node, DoneFunc, error) {
	ns, _, e := s.resolveSnap(ctx, key, fs...)
	if e != nil {
		return Node{}, nil, e
	}
	if bb, ok := s.bal.(*balancer); ok {
		return bb.pickFor(ctx, key, ns)
	}
	return s.bal.Pick(ctx, ns)
}
