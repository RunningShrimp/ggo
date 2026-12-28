// Package koanfconfig merges Koanf providers into versioned JSON snapshots.
// A Source owns its providers. Watch cancellation or OnStop ends its lifetime.
// Providers must bound reads and release blocking Watch calls from Unwatch or
// Close. The adapter reports shutdown timeouts via WithOnError, but Go cannot
// interrupt a third-party method that ignores its own cancellation mechanism.
// Error callbacks should return promptly.
package koanfconfig

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/knadh/koanf/maps"
	"github.com/knadh/koanf/v2"
)

type ProviderFactory func(context.Context) (koanf.Provider, koanf.Parser, error)

// ProviderPair accepts either a provider and optional parser or a lazy factory.
type ProviderPair struct {
	Provider koanf.Provider
	Parser   koanf.Parser
	Factory  ProviderFactory
}

type config struct {
	name, delim string
	pairs       []ProviderPair
	watch       bool
	max         int64
	onError     func(error)
}
type Option func(*config) error

func WithName(name string) Option       { return func(c *config) error { c.name = name; return nil } }
func WithDelim(delim string) Option     { return func(c *config) error { c.delim = delim; return nil } }
func WithMaxBytes(n int64) Option       { return func(c *config) error { c.max = n; return nil } }
func WithWatch(enabled bool) Option     { return func(c *config) error { c.watch = enabled; return nil } }
func WithOnError(fn func(error)) Option { return func(c *config) error { c.onError = fn; return nil } }
func WithProvider(p koanf.Provider, parser koanf.Parser) Option {
	return WithProviders(ProviderPair{Provider: p, Parser: parser})
}
func WithProviders(pairs ...ProviderPair) Option {
	return func(c *config) error {
		if len(pairs) == 0 {
			return errors.New("koanf: empty provider list")
		}
		for _, p := range pairs {
			if p.Factory != nil && (p.Provider != nil || p.Parser != nil) || p.Factory == nil && !p.valid() {
				return errors.New("koanf: invalid provider pair")
			}
		}
		c.pairs = append(c.pairs, pairs...)
		return nil
	}
}
func (p ProviderPair) valid() bool {
	return !contract.IsNil(p.Provider) && (p.Parser == nil || !contract.IsNil(p.Parser))
}

type Source struct {
	cfg          config
	reads        sync.Mutex
	mu           sync.Mutex
	stopped      bool
	done         chan struct{}
	stopErr      error
	last         string
	cancel       func()
	pendingWatch bool
	wg           sync.WaitGroup
}

func New(opts ...Option) (*Source, error) {
	c := config{name: "koanf", delim: ".", max: 4 << 20, onError: func(err error) { slog.Error("koanf: provider failure", "error", err) }}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("koanf: nil option")
		}
		if err := opt(&c); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(c.name) == "" || c.delim == "" || c.max <= 0 || c.onError == nil || len(c.pairs) == 0 {
		return nil, errors.New("koanf: invalid source configuration")
	}
	return &Source{cfg: c, done: make(chan struct{})}, nil
}
func (s *Source) Name() string                      { return s.cfg.name }
func (s *Source) OnStart(ctx context.Context) error { return s.Health(ctx) }
func (s *Source) Health(ctx context.Context) error  { _, err := s.Load(ctx); return err }

// Isolate provider-owned maps before Koanf recursively merges them.
type bounded struct {
	koanf.Provider
	max int64
}

func (b bounded) Read() (map[string]any, error) {
	m, err := b.Provider.Read()
	if err != nil {
		return nil, err
	}
	return maps.Copy(m), nil
}
func (b bounded) ReadBytes() ([]byte, error) {
	data, err := b.Provider.ReadBytes()
	if err == nil && int64(len(data)) > b.max {
		return nil, errors.New("koanf: input exceeds byte limit")
	}
	return data, err
}

func (s *Source) Load(ctx context.Context) (ev spi.ConfigEvent, err error) {
	defer func() {
		if p := recover(); p != nil {
			ev = spi.ConfigEvent{}
			err = fmt.Errorf("koanf: load panic: %v", p)
		}
	}()
	s.reads.Lock()
	defer s.reads.Unlock()
	k := koanf.New(s.cfg.delim)
	for i, p := range s.cfg.pairs {
		if err := ctx.Err(); err != nil {
			return ev, err
		}
		s.mu.Lock()
		stopped := s.stopped
		s.mu.Unlock()
		if stopped {
			return ev, errors.New("koanf: stopped")
		}
		if p.Factory != nil {
			provider, parser, err := p.Factory(ctx)
			if err != nil {
				return ev, fmt.Errorf("koanf: provider %d: %w", i, err)
			}
			p = ProviderPair{Provider: provider, Parser: parser}
			if !p.valid() {
				return ev, errors.Join(errors.New("koanf: factory returned invalid provider pair"), release(provider, false))
			}
			s.mu.Lock()
			if s.stopped {
				s.mu.Unlock()
				return ev, errors.Join(errors.New("koanf: stopped"), release(provider, false))
			}
			s.cfg.pairs[i] = p
			s.mu.Unlock()
		}
		if err := k.Load(bounded{p.Provider, s.cfg.max}, p.Parser); err != nil {
			return ev, fmt.Errorf("koanf: load provider %d: %w", i, err)
		}
	}
	data, err := json.Marshal(k.Raw())
	if err != nil {
		return ev, fmt.Errorf("koanf: encode snapshot: %w", err)
	}
	if int64(len(data)) > s.cfg.max {
		return ev, errors.New("koanf: snapshot exceeds byte limit")
	}
	if err := ctx.Err(); err != nil {
		return ev, err
	}
	hash := sha256.Sum256(data)
	ev = spi.ConfigEvent{Data: data, Format: spi.FormatJSON, Version: hex.EncodeToString(hash[:])}
	s.mu.Lock()
	s.last = ev.Version
	s.mu.Unlock()
	return ev, nil
}

// Different layers may parse the same provider. Retain declaration order for
// Load, but register and release each provider pointer just once. Hold s.mu.
func (s *Source) providers() []koanf.Provider {
	seen := make(map[koanf.Provider]bool)
	var out []koanf.Provider
	for _, pair := range s.cfg.pairs {
		p := pair.Provider
		if p == nil { // Factory not yet resolved.
			continue
		}
		if reflect.TypeOf(p).Kind() == reflect.Pointer {
			if seen[p] {
				continue
			}
			seen[p] = true
		}
		out = append(out, p)
	}
	return out
}

func cleanup(hook string, fn func() error) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("koanf: %s panic: %v", hook, p)
		}
	}()
	return fn()
}

func release(p koanf.Provider, watch bool) error {
	if contract.IsNil(p) {
		return nil
	}
	var err error
	if u, ok := p.(interface{ Unwatch() error }); ok && watch {
		err = cleanup("Unwatch", u.Unwatch)
	}
	if c, ok := p.(io.Closer); ok {
		err = errors.Join(err, cleanup("Close", c.Close))
	}
	return err
}

func (s *Source) shutdown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return
	}
	s.stopped = true
	watching := s.cancel != nil || s.pendingWatch
	if s.cancel != nil {
		s.cancel()
	}
	providers := s.providers()
	go func() {
		defer close(s.done)
		defer func() {
			if p := recover(); p != nil {
				s.stopErr = fmt.Errorf("koanf: shutdown panic: %v", p)
			}
		}()
		// Isolate slow providers without spawning one goroutine per layer.
		// Hooks for a single provider still run sequentially.
		jobs := make(chan int)
		errs := make([]error, len(providers))
		for range min(8, len(providers)) {
			s.wg.Go(func() {
				for i := range jobs {
					errs[i] = release(providers[i], watching)
				}
			})
		}
		for i := range slices.Backward(providers) {
			jobs <- i
		}
		close(jobs)
		s.wg.Wait()
		s.stopErr = errors.Join(errs...)
	}()
}
func (s *Source) OnStop(ctx context.Context) error {
	s.shutdown()
	if _, hasDeadline := ctx.Deadline(); !hasDeadline {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Second)
		defer cancel()
	}
	select {
	case <-s.done:
		return s.stopErr
	case <-ctx.Done():
		return ctx.Err()
	}
}
