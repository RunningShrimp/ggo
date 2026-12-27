package koanfconfig_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	cfg "github.com/RunningShrimp/ggo/contrib/config/koanf"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
	parser "github.com/knadh/koanf/parsers/json"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"
	"go.uber.org/goleak"
)

type provider struct {
	mu              sync.Mutex
	value           int
	cb              func(any, error)
	fail            error
	unwatch, closed atomic.Int32
}

func (p *provider) Read() (map[string]any, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return map[string]any{"app": map[string]any{"port": p.value}}, p.fail
}
func (p *provider) ReadBytes() ([]byte, error) { return nil, errors.New("unexpected byte reader") }
func (p *provider) Watch(cb func(any, error)) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.cb = cb
	return nil
}
func (p *provider) Unwatch() error { p.unwatch.Add(1); return nil }
func (p *provider) Close() error   { p.closed.Add(1); return nil }
func (p *provider) trigger(port int, err error) {
	p.mu.Lock()
	p.value = port
	cb := p.cb
	p.mu.Unlock()
	cb(nil, err)
}
func source(t *testing.T, opts ...cfg.Option) *cfg.Source {
	t.Helper()
	s, err := cfg.New(opts...)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestConfigSource(t *testing.T) {
	factory := func(t *testing.T) *cfg.Source {
		return source(t, cfg.WithProvider(&provider{}, nil), cfg.WithWatch(true))
	}
	spitest.TestConfigSource(t, func(t *testing.T) spi.ConfigSource { return factory(t) })
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component { return factory(t) })
}

func TestKoanfLoadLayersAndLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.json")
	write := func(data string) {
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"app":{"name":"svc","port":1}}`)
	var calls int
	factory := func(ctx context.Context) (koanf.Provider, koanf.Parser, error) {
		calls++
		return &provider{value: 2}, nil, ctx.Err()
	}
	s := source(t, cfg.WithName("layered"), cfg.WithDelim("/"), cfg.WithProviders(cfg.ProviderPair{Provider: file.Provider(path), Parser: parser.Parser()}, cfg.ProviderPair{Factory: factory}))
	if s.Name() != "layered" {
		t.Fatal(s.Name())
	}
	read := func(want string) string {
		t.Helper()
		ev, err := s.Load(t.Context())
		if err != nil || ev.Format != spi.FormatJSON || string(ev.Data) != want || len(ev.Version) != 64 {
			t.Fatalf("load %s version=%s err=%v", ev.Data, ev.Version, err)
		}
		return ev.Version
	}
	const want = `{"app":{"name":"svc","port":2}}`
	first := read(want)
	if read(want) != first {
		t.Fatal("unstable digest")
	}
	write(`{}`)
	if read(`{"app":{"port":2}}`) == first || calls != 1 {
		t.Fatalf("stale digest or repeated factory, calls=%d", calls)
	}
	if ch, err := s.Watch(t.Context()); ch != nil || err != nil {
		t.Fatalf("static source: %v %v", ch, err)
	}
	write("        {}")
	tiny := source(t, cfg.WithProvider(file.Provider(path), parser.Parser()), cfg.WithMaxBytes(2))
	if _, err := tiny.Load(t.Context()); err == nil {
		t.Fatal("oversized raw input")
	}
	tiny = source(t, cfg.WithProvider(&provider{}, nil), cfg.WithMaxBytes(2))
	if _, err := tiny.Load(t.Context()); err == nil {
		t.Fatal("oversized merged output")
	}
	if err := s.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(t.Context()); err == nil {
		t.Fatal("stopped source reopened")
	}
}
func TestKoanfWatchCancelNoPanicNoLeak(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	p := new(provider)
	errs := make(chan error, 1)
	s := source(t, cfg.WithProvider(p, nil), cfg.WithWatch(true), cfg.WithOnError(func(err error) { errs <- err }))
	if _, err := s.Load(ctx); err != nil {
		t.Fatal(err)
	}
	ch, err := s.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Watch(ctx); err == nil {
		t.Fatal("duplicate watch")
	}
	p.trigger(1, nil)
	select {
	case e := <-ch:
		if string(e.Data) != `{"app":{"port":1}}` {
			t.Fatalf("got %s", e.Data)
		}
	case <-time.After(time.Second):
		t.Fatal("no update")
	}
	boom := errors.New("watch failed")
	p.trigger(1, nil)
	p.trigger(1, boom)
	select {
	case err := <-errs:
		if !errors.Is(err, boom) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("missing provider error")
	}
	p.trigger(2, nil)
	select {
	case e := <-ch:
		if string(e.Data) != `{"app":{"port":2}}` {
			t.Fatalf("duplicate version sent %s", e.Data)
		}
	case <-time.After(time.Second):
		t.Fatal("no second update")
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for i := range 100 {
				p.trigger(3+i, nil)
			}
		})
	}
	cancel()
	wg.Wait()
	if err := s.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if p.unwatch.Load() != 1 || p.closed.Load() != 1 {
		t.Fatal("resources not released exactly once")
	}
	p.trigger(77, nil)
	deadline := time.After(time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				return
			}
		case <-deadline:
			t.Fatal("watch did not close")
		}
	}
}

type stuckProvider struct {
	provider
	release chan struct{}
}

func (p *stuckProvider) Watch(func(any, error)) error { <-p.release; return nil }
func (p *stuckProvider) Unwatch() error               { close(p.release); return nil }
func TestKoanfBlockingProviderCancellation(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	p := &stuckProvider{release: make(chan struct{})}
	errs := make(chan error, 1)
	s := source(t, cfg.WithProvider(p, nil), cfg.WithWatch(true), cfg.WithOnError(func(err error) { errs <- err }))
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := s.Watch(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("watch deadline: %v", err)
	}
	select {
	case err := <-errs:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("blocked watch not reported")
	}
	if err := s.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
}
func TestKoanfInvalidOptions(t *testing.T) {
	for _, opt := range []cfg.Option{nil, cfg.WithProvider((*provider)(nil), nil), cfg.WithProvider(&provider{}, (*parser.JSON)(nil)), cfg.WithMaxBytes(0), cfg.WithName(" "), cfg.WithDelim(""), cfg.WithOnError(nil), cfg.WithProviders(), cfg.WithProviders(cfg.ProviderPair{Provider: &provider{}, Factory: func(context.Context) (koanf.Provider, koanf.Parser, error) { return nil, nil, nil }})} {
		if _, err := cfg.New(cfg.WithProvider(&provider{}, nil), opt); err == nil {
			t.Fatal("invalid option accepted")
		}
	}
	if _, err := cfg.New(); err == nil {
		t.Fatal("empty source accepted")
	}
}

func TestKoanfInvalidFactoryReleasesProvider(t *testing.T) {
	p := new(provider)
	s := source(t, cfg.WithProviders(cfg.ProviderPair{Factory: func(context.Context) (koanf.Provider, koanf.Parser, error) {
		return p, (*parser.JSON)(nil), nil
	}}))
	if _, err := s.Load(t.Context()); err == nil {
		t.Fatal("invalid parser accepted")
	}
	if err := s.OnStop(t.Context()); err != nil || p.closed.Load() != 1 {
		t.Fatalf("close count=%d, err=%v", p.closed.Load(), err)
	}
}

func TestFactoryPanicReturnsErrorAndReleasesEarlierLayers(t *testing.T) {
	first := &provider{}
	s, err := cfg.New(cfg.WithProvider(first, nil), cfg.WithProviders(cfg.ProviderPair{Factory: func(context.Context) (koanf.Provider, koanf.Parser, error) { panic("factory") }}))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.OnStart(t.Context()); err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("factory panic was not reported: %v", err)
	}
	if err := s.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if first.closed.Load() != 1 {
		t.Fatal("previous layer was not released exactly once")
	}
}
