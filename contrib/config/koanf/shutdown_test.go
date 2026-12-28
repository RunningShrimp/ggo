package koanfconfig_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	cfg "github.com/RunningShrimp/ggo/contrib/config/koanf"
	"go.uber.org/goleak"
)

type cleanupProvider struct {
	provider
	onUnwatch, onClose func() error
}

func (p *cleanupProvider) Unwatch() error {
	p.unwatch.Add(1)
	if p.onUnwatch != nil {
		return p.onUnwatch()
	}
	return nil
}

func (p *cleanupProvider) Close() error {
	p.closed.Add(1)
	if p.onClose != nil {
		return p.onClose()
	}
	return nil
}

func assertReleased(t *testing.T, ps ...*cleanupProvider) {
	t.Helper()
	for i, p := range ps {
		if p.unwatch.Load() != 1 || p.closed.Load() != 1 {
			t.Errorf("provider %d: Unwatch=%d Close=%d", i, p.unwatch.Load(), p.closed.Load())
		}
	}
}

func TestKoanfCleanupPanicIsolatedPerHook(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	failure := errors.New("close failed")
	first := &cleanupProvider{onClose: func() error { return failure }}
	last := &cleanupProvider{
		onUnwatch: func() error { panic("unwatch panicked") },
		onClose:   func() error { panic("close panicked") },
	}
	reported := make(chan error, 1)
	s := source(t, cfg.WithProvider(first, nil), cfg.WithProvider(last, nil),
		cfg.WithWatch(true), cfg.WithOnError(func(err error) { reported <- err }))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := s.Watch(ctx); err != nil {
		t.Fatal(err)
	}
	cancel()
	verify := func(err error) {
		t.Helper()
		if !errors.Is(err, failure) || !strings.Contains(err.Error(), "unwatch panicked") || !strings.Contains(err.Error(), "close panicked") {
			t.Errorf("missing shutdown errors: %v", err)
		}
	}
	for range 2 {
		verify(s.OnStop(t.Context()))
	}
	select {
	case err := <-reported:
		verify(err)
	case <-time.After(time.Second):
		t.Fatal("shutdown failure not reported")
	}
	assertReleased(t, first, last)
}

func TestKoanfBlockedCleanupDoesNotStarvePeers(t *testing.T) {
	for _, hook := range []string{"Unwatch", "Close"} {
		t.Run(hook, func(t *testing.T) {
			defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
			gate := make(chan struct{})
			resume := sync.OnceFunc(func() { close(gate) })
			defer resume()
			block := func() error { <-gate; return nil }
			last := new(cleanupProvider)
			if hook == "Unwatch" {
				last.onUnwatch = block
			} else {
				last.onClose = block
			}
			released := make(chan struct{})
			first := &cleanupProvider{onClose: func() error { close(released); return nil }}
			s := source(t, cfg.WithProvider(first, nil), cfg.WithProvider(last, nil), cfg.WithWatch(true))
			out, err := s.Watch(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := s.OnStop(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("blocked shutdown did not respect context: %v", err)
			}
			select {
			case _, ok := <-out:
				if ok {
					t.Fatal("unexpected snapshot")
				}
			case <-time.After(time.Second):
				t.Fatal("blocked hook delayed watch cancellation")
			}
			select {
			case <-released:
			case <-time.After(500 * time.Millisecond):
				t.Fatal("blocked hook prevented independent provider shutdown")
			}
			if err := s.OnStop(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("reported success before blocked hook returned: %v", err)
			}
			resume()
			if err := s.OnStop(t.Context()); err != nil {
				t.Fatal(err)
			}
			assertReleased(t, first, last)
		})
	}
}

func TestKoanfCleanupConcurrencyBound(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	const providers = 32
	gate := make(chan struct{})
	resume := sync.OnceFunc(func() { close(gate) })
	defer resume()
	entered := make(chan struct{}, providers)
	opts := make([]cfg.Option, providers)
	for i := range opts {
		opts[i] = cfg.WithProvider(&cleanupProvider{onClose: func() error {
			entered <- struct{}{}
			<-gate
			return nil
		}}, nil)
	}
	s := source(t, opts...)
	done := make(chan error, 1)
	go func() { done <- s.OnStop(t.Context()) }()
	for range 8 {
		select {
		case <-entered:
		case <-time.After(500 * time.Millisecond):
			t.Fatal("unused cleanup workers")
		}
	}
	select {
	case <-entered:
		t.Fatal("more than eight hooks ran concurrently")
	case <-time.After(20 * time.Millisecond):
	}
	resume()
	if err := <-done; err != nil || len(entered) != providers-8 {
		t.Fatalf("shutdown did not join all hooks: %v (%d remaining)", err, len(entered))
	}
}

func TestKoanfSharedProviderSingleRelease(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	p := new(cleanupProvider)
	s := source(t, cfg.WithProvider(p, nil), cfg.WithProvider(p, nil), cfg.WithWatch(true))
	if _, err := s.Watch(t.Context()); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if err := s.OnStop(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	assertReleased(t, p)
}

func TestKoanfFailedWatchDoesNotDestroySource(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	failWatch := true
	fp := &flakyWatchProvider{fail: &failWatch}
	s := source(t, cfg.WithProvider(fp, nil), cfg.WithWatch(true))
	if _, err := s.Watch(t.Context()); err == nil {
		t.Fatal("expected watch setup error")
	}
	if _, err := s.Load(t.Context()); err != nil {
		t.Fatalf("source was destroyed by failed Watch: %v", err)
	}
	failWatch = false
	ch, err := s.Watch(t.Context())
	if err != nil {
		t.Fatalf("retry Watch failed: %v", err)
	}
	fp.trigger(42, nil)
	select {
	case ev := <-ch:
		if !strings.Contains(string(ev.Data), "42") {
			t.Fatalf("unexpected event data: %s", ev.Data)
		}
	case <-time.After(time.Second):
		t.Fatal("missing update event on retried Watch")
	}
	if err := s.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
}

type flakyWatchProvider struct {
	provider
	fail *bool
}

func (p *flakyWatchProvider) Watch(fn func(any, error)) error {
	if *p.fail {
		return errors.New("temporary watch failure")
	}
	return p.provider.Watch(fn)
}

func TestKoanfOnStopPreservesCallerDeadline(t *testing.T) {
	defer goleak.VerifyNone(t, goleak.IgnoreCurrent())
	gate := make(chan struct{})
	defer close(gate)
	p := &cleanupProvider{onClose: func() error { <-gate; return nil }}
	s := source(t, cfg.WithProvider(p, nil))
	ctx, cancel := context.WithTimeout(t.Context(), 1200*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.OnStop(ctx) }()
	select {
	case err := <-done:
		t.Fatalf("OnStop ignored longer caller deadline and returned early: %v", err)
	case <-time.After(1100 * time.Millisecond):
	}
	if err := <-done; !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("expected deadline exceeded, got %v", err)
	}
}
