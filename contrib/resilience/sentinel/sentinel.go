// Package sentinelresilience adapts Sentinel flow rules to the gGo limiter SPI.
package sentinelresilience

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
	sentinel "github.com/alibaba/sentinel-golang/api"
	"github.com/alibaba/sentinel-golang/core/flow"
)

type config struct {
	name    string
	retry   time.Duration
	rules   []*flow.Rule
	source  spi.ConfigSource
	onError func(error)
}

// Option configures a Sentinel-backed Limiter.
type Option func(*config) error

// WithName sets the component name reported to host.Host.
func WithName(name string) Option {
	return func(c *config) error {
		if strings.TrimSpace(name) == "" {
			return errors.New("sentinel: empty name")
		}
		c.name = name
		return nil
	}
}

// WithRules sets initial flow rules validated in New and installed in OnStart.
func WithRules(rules []*flow.Rule) Option {
	return func(c *config) error {
		if rules == nil {
			return errors.New("sentinel: nil rules")
		}
		c.rules = rules
		return nil
	}
}

// WithRuleSource configures a dynamic JSON rule source loaded and watched in OnStart.
func WithRuleSource(src spi.ConfigSource) Option {
	return func(c *config) error {
		if contract.IsNil(src) {
			return errors.New("sentinel: nil source")
		}
		c.source = src
		return nil
	}
}

// WithDefaultRetryAfter sets the Retry-After hint returned when a request is blocked.
func WithDefaultRetryAfter(d time.Duration) Option {
	return func(c *config) error {
		if d <= 0 {
			return errors.New("sentinel: retry delay must be positive")
		}
		c.retry = d
		return nil
	}
}

// WithOnError sets the callback invoked on invalid dynamic rule snapshots or watch errors.
func WithOnError(fn func(error)) Option {
	return func(c *config) error {
		if fn == nil {
			return errors.New("sentinel: nil error handler")
		}
		c.onError = fn
		return nil
	}
}

// Sentinel keeps statistics process-wide, including for resources whose
// rules have been cleared. Bound lifetime cardinality and never create an
// SDK resource from an unmatched request key.
const maxResources = 1024

type resource struct {
	mu    sync.Mutex
	rules []*flow.Rule
}

// Limiter implements spi.Limiter and host.Component backed by sentinel-golang.
type Limiter struct {
	cfg     config
	prefix  string
	mu      sync.RWMutex
	pending map[string]*resource
	active  map[string]*resource
	known   map[string]bool
	stopped bool
	cancel  context.CancelFunc
	done    chan struct{}
}

// New constructs a validated Sentinel Limiter. Initial rules are validated and
// cloned here, then installed into sentinel-golang during OnStart.
func New(opts ...Option) (*Limiter, error) {
	c := config{
		name:    "sentinel",
		retry:   time.Second,
		onError: func(err error) { slog.Error("sentinel rule watch", "error", err) },
	}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("sentinel: nil option")
		}
		if err := opt(&c); err != nil {
			return nil, err
		}
	}
	if c.rules == nil && c.source == nil {
		return nil, errors.New("sentinel: missing rules or rule source")
	}
	rules := c.rules
	c.rules = nil
	l := &Limiter{cfg: c, prefix: "ggo/" + rand.Text() + "/", known: make(map[string]bool)}
	if rules != nil {
		prepared, err := l.prepareRules(rules)
		if err != nil {
			return nil, err
		}
		l.pending = prepared
	}
	return l, nil
}

// Name returns the configured component name.
func (l *Limiter) Name() string { return l.cfg.name }

func (l *Limiter) prepareRules(rules []*flow.Rule) (map[string]*resource, error) {
	if rules == nil || len(rules) > maxResources {
		return nil, errors.New("sentinel: missing or oversized snapshot")
	}
	next := make(map[string]*resource)
	include := func(k string) {
		if next[k] == nil {
			next[k] = &resource{}
		}
	}
	for i, r := range rules {
		if err := flow.IsValidRule(r); err != nil {
			return nil, fmt.Errorf("sentinel: rule %d: %w", i, err)
		}
		invalid := strings.TrimSpace(r.Resource) == "" ||
			math.IsNaN(r.Threshold) || math.IsInf(r.Threshold, 0) ||
			r.TokenCalculateStrategy > flow.MemoryAdaptive ||
			r.ControlBehavior > flow.Throttling ||
			(r.ControlBehavior == flow.Throttling && r.MaxQueueingTimeMs > 0)
		if invalid {
			return nil, fmt.Errorf("sentinel: invalid or unsupported rule %d", i)
		}
		cp := *r
		cp.Resource = l.prefix + r.Resource
		if r.RelationStrategy == flow.AssociatedResource {
			include(r.RefResource)
			cp.RefResource = l.prefix + r.RefResource
		}
		include(r.Resource)
		next[r.Resource].rules = append(next[r.Resource].rules, &cp)
	}
	return next, nil
}

// ReloadRules replaces the complete snapshot. An explicit [] clears rules.
// Queued throttling sleeps inside Sentinel without context cancellation, so
// only non-waiting decisions are supported by the limiter SPI.
func (l *Limiter) ReloadRules(rules []*flow.Rule) error {
	next, err := l.prepareRules(rules)
	if err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.stopped {
		return errors.New("sentinel: stopped")
	}
	if err := l.installPreparedLocked(next); err != nil {
		return err
	}
	l.pending = nil
	return nil
}

func (l *Limiter) installPreparedLocked(next map[string]*resource) error {
	total := len(l.known)
	for k := range next {
		if !l.known[k] {
			total++
		}
	}
	if total > maxResources {
		return errors.New("sentinel: resource limit reached")
	}

	// The SDK silently skips unsupported rules. Confirm each installation;
	// restore all affected keys on a partial failure before admitting traffic.
	rollbackInstalled := func(err error) error {
		for key := range next {
			var old []*flow.Rule
			if prev := l.active[key]; prev != nil {
				old = prev.rules
			}
			_, rollback := flow.LoadRulesOfResource(l.prefix+key, old)
			err = errors.Join(err, rollback)
		}
		return err
	}
	for k, v := range next {
		name := l.prefix + k
		_, err := flow.LoadRulesOfResource(name, v.rules)
		if err == nil && len(flow.GetRulesOfResource(name)) == len(v.rules) {
			continue
		}
		if err == nil {
			err = errors.New("sentinel: incomplete rule installation")
		}
		return rollbackInstalled(err)
	}
	var cleared []string
	for k := range l.active {
		if next[k] == nil {
			if err := flow.ClearRulesOfResource(l.prefix + k); err != nil {
				cleared = append(cleared, k)
				for _, ck := range cleared {
					_, rollback := flow.LoadRulesOfResource(l.prefix+ck, l.active[ck].rules)
					err = errors.Join(err, rollback)
				}
				return rollbackInstalled(err)
			}
			cleared = append(cleared, k)
		}
	}
	for k := range next {
		l.known[k] = true
	}
	l.active = next
	return nil
}

func (l *Limiter) clearActiveLocked() error {
	var err error
	for k := range l.active {
		err = errors.Join(err, flow.ClearRulesOfResource(l.prefix+k))
	}
	l.active = nil
	return err
}

// Allow checks the Sentinel flow rule for key. Returns an error before OnStart or after OnStop.
func (l *Limiter) Allow(ctx context.Context, key string) (bool, time.Duration, error) {
	if ctx == nil {
		return false, 0, errors.New("sentinel: nil context")
	}
	l.mu.RLock()
	defer l.mu.RUnlock()
	if err := ctx.Err(); err != nil {
		return false, 0, err
	}
	if l.stopped || l.active == nil {
		return false, 0, errors.New("sentinel: not ready")
	}
	res := l.active[key]
	if res == nil {
		return true, 0, nil
	}
	// Sentinel checks and records a pass in separate slots. Serialize those
	// steps per resource so concurrent callers cannot exceed a burst.
	res.mu.Lock()
	defer res.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return false, 0, err
	}
	entry, blocked := sentinel.Entry(l.prefix + key)
	if blocked != nil {
		return false, l.cfg.retry, nil
	}
	entry.Exit()
	return true, 0, nil
}

// Middleware adapts the Limiter to core/spi.Middleware using CallMeta.Operation as key.
func (l *Limiter) Middleware() spi.Middleware {
	return func(next spi.Invoker) spi.Invoker {
		return func(ctx context.Context, meta *spi.CallMeta, req any) (any, error) {
			if meta == nil || meta.Operation == "" {
				return nil, contract.NewError(contract.KindInvalidArgument, "", "missing operation")
			}
			ok, _, err := l.Allow(ctx, meta.Operation)
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, contract.NewError(contract.KindRateLimited, "", "rate limit exceeded")
			}
			return next(ctx, meta, req)
		}
	}
}
