package openfeatureflags

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/open-feature/go-sdk/openfeature"
)

type provider struct {
	openfeature.NoopProvider
	starts, stops atomic.Int32
	initErr       error
	label         string
	resolve       func(context.Context, openfeature.FlattenedContext) openfeature.BoolResolutionDetail
}

func (p *provider) Init(openfeature.EvaluationContext) error {
	p.starts.Add(1)
	return p.initErr
}
func (p *provider) Shutdown() { p.stops.Add(1) }
func (p *provider) BooleanEvaluation(ctx context.Context, _ string, _ bool, ec openfeature.FlattenedContext) openfeature.BoolResolutionDetail {
	return p.resolve(ctx, ec)
}
func (p *provider) StringEvaluation(_ context.Context, _ string, _ string, _ openfeature.FlattenedContext) openfeature.StringResolutionDetail {
	return openfeature.StringResolutionDetail{Value: p.label}
}
func (p *provider) IntEvaluation(_ context.Context, _ string, v int64, _ openfeature.FlattenedContext) openfeature.IntResolutionDetail {
	return openfeature.IntResolutionDetail{Value: v + 1}
}

func start(t *testing.T, opts ...Option) *Evaluator {
	t.Helper()
	e, err := New(opts...)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.OnStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := e.OnStop(ctx); err != nil {
			t.Error(err)
		}
	})
	return e
}

func TestOpenFeatureEvaluator_TenantContextPropagation(t *testing.T) {
	ctx := contract.ContextWithPrincipal(t.Context(), contract.Principal{Tenant: "principal-tenant", Subject: "u-1"})
	ctx = contract.ContextWithTenant(ctx, "ctx-tenant")
	fetched := make(chan openfeature.FlattenedContext, 1)
	p := &provider{resolve: func(ctx context.Context, values openfeature.FlattenedContext) openfeature.BoolResolutionDetail {
		if d, ok := ctx.Deadline(); !ok || time.Until(d) > 100*time.Millisecond {
			t.Error("missing default evaluation budget")
		}
		fetched <- values
		return openfeature.BoolResolutionDetail{Value: true}
	}}
	e := start(t, WithProvider(p))
	if e.client.Metadata().Domain() != "ggo" || e.Name() == "" {
		t.Fatal("missing default domain or name")
	}
	attrs := map[string]any{"team": "orders", "tenant": "spoof", "subject": "spoof", openfeature.TargetingKey: "spoof"}
	for _, tc := range []struct {
		eval                 spi.EvalContext
		tenant, subject, key string
	}{
		{spi.EvalContext{}, "ctx-tenant", "u-1", "u-1"},
		{spi.EvalContext{Tenant: "app-tenant", Subject: "app-user"}, "app-tenant", "app-user", "app-user"},
		{spi.EvalContext{TargetingKey: "cohort"}, "ctx-tenant", "u-1", "cohort"},
	} {
		tc.eval.Attributes = attrs
		if !e.BoolValue(ctx, "feature", false, tc.eval) {
			t.Fatal("bool fallback")
		}
		want := map[string]any{"tenant": tc.tenant, "subject": tc.subject, openfeature.TargetingKey: tc.key, "team": "orders"}
		if got := <-fetched; !maps.Equal(got, want) {
			t.Fatalf("evaluation context %v, want %v", got, want)
		}
	}
	if attrs["tenant"] != "spoof" || attrs["subject"] != "spoof" || attrs[openfeature.TargetingKey] != "spoof" {
		t.Fatal("modified caller's attributes")
	}
}

func TestOpenFeatureEvaluator_TimeoutFallbackDefault(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var log bytes.Buffer
		release := make(chan struct{})
		var pending atomic.Int32
		p := &provider{resolve: func(ctx context.Context, _ openfeature.FlattenedContext) openfeature.BoolResolutionDetail {
			pending.Add(1)
			defer pending.Add(-1)
			if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 20*time.Millisecond {
				t.Error("missing evaluation timeout")
			}
			<-release // An uncooperative provider must not breach the caller's deadline.
			return openfeature.BoolResolutionDetail{Value: false}
		}}
		e := start(t, WithProvider(p), WithEvalTimeout(20*time.Millisecond), WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
		began := time.Now()
		if !e.BoolValue(t.Context(), "slow", true, spi.EvalContext{}) || time.Since(began) != 20*time.Millisecond || pending.Load() != 1 {
			t.Fatal("deadline ignored")
		}
		ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer cancel()
		if !e.BoolValue(ctx, "slow", true, spi.EvalContext{}) || time.Since(began) != 21*time.Millisecond {
			t.Fatal("caller deadline overridden")
		}
		if strings.Count(log.String(), "level=WARN") != 1 {
			t.Fatalf("warnings not rate-limited: %q", log.String())
		}
		for range 128 {
			if !e.BoolValue(t.Context(), "slow", true, spi.EvalContext{}) {
				t.Fatal("lost fallback while overloaded")
			}
		}
		if n := pending.Load(); n < 1 || n >= 128 {
			t.Fatalf("unbounded provider calls: %d", n)
		}
		stopCtx, stopCancel := context.WithTimeout(t.Context(), time.Millisecond)
		defer stopCancel()
		if err := e.OnStop(stopCtx); !errors.Is(err, context.DeadlineExceeded) || p.stops.Load() != 0 {
			t.Fatalf("shutdown should wait for active calls: %v", err)
		}
		close(release)
		if err := e.OnStop(t.Context()); err != nil || p.stops.Load() != 1 || pending.Load() != 0 {
			t.Fatalf("failed to drain: %v", err)
		}
	})
}

func TestOpenFeatureEvaluator_DomainIsolationAndLifecycle(t *testing.T) {
	a, b := &provider{label: "a"}, &provider{label: "b"}
	ea := start(t, WithDomain("orders"), WithProvider(a))
	eb := start(t, WithDomain("orders"), WithProvider(b))
	if ea.client.Metadata().Domain() != "orders" || eb.client.Metadata().Domain() != "orders" {
		t.Fatal("custom domain ignored")
	}
	if err := ea.OnStart(t.Context()); err != nil || a.starts.Load() != 1 {
		t.Fatal("duplicate start")
	}
	if got, err := openfeature.NewClient("orders").StringValue(t.Context(), "color", "global", openfeature.EvaluationContext{}); err != nil || got != "global" {
		t.Fatalf("global SDK state changed: %q %v", got, err)
	}
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			if ea.StringValue(t.Context(), "color", "off", spi.EvalContext{}) != "a" || eb.StringValue(t.Context(), "color", "off", spi.EvalContext{}) != "b" {
				t.Error("shared client state")
			}
		})
	}
	wg.Wait()
	if err := ea.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := ea.OnStop(t.Context()); err != nil || a.stops.Load() != 1 || b.stops.Load() != 0 {
		t.Fatal("bad shutdown count")
	}
	if got := ea.IntValue(t.Context(), "limit", 41, spi.EvalContext{}); got != 41 {
		t.Fatal("used stopped client")
	}
	if got := eb.IntValue(t.Context(), "limit", 41, spi.EvalContext{}); got != 42 {
		t.Fatal("second client stopped")
	}
	// Successful re-binding proves that the original SDK API released its provider.
	if got := start(t, WithProvider(a)).StringValue(t.Context(), "color", "off", spi.EvalContext{}); got != "a" {
		t.Fatal("provider not unbound")
	}
}

func TestOpenFeatureEvaluator_FailureAndPanic(t *testing.T) {
	var calls atomic.Int32
	p := &provider{resolve: func(_ context.Context, _ openfeature.FlattenedContext) openfeature.BoolResolutionDetail {
		switch calls.Add(1) {
		case 1:
			panic("private provider data")
		case 2:
			return openfeature.BoolResolutionDetail{Value: true, ProviderResolutionDetail: openfeature.ProviderResolutionDetail{ResolutionError: openfeature.NewGeneralResolutionError("private provider data")}}
		}
		return openfeature.BoolResolutionDetail{Value: true}
	}}
	var log bytes.Buffer
	e := start(t, WithProvider(p), WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if e.BoolValue(ctx, "f", false, spi.EvalContext{}) || calls.Load() != 0 {
		t.Fatal("called provider after cancellation")
	}
	for _, want := range []bool{false, false, true} {
		if got := e.BoolValue(t.Context(), "f", false, spi.EvalContext{}); got != want {
			t.Fatalf("got %v want %v", got, want)
		}
	}
	if strings.Contains(log.String(), "private provider data") || strings.Count(log.String(), "level=WARN") != 1 {
		t.Fatalf("warning: %v", log.String())
	}
}

func TestOpenFeatureEvaluator_OptionsAndFailedStart(t *testing.T) {
	if _, err := New(); err == nil {
		t.Fatal("provider required")
	}
	for _, opt := range []Option{nil, WithLogger(nil), WithEvalTimeout(0), WithDomain(" "), WithProvider((*provider)(nil))} {
		if _, err := New(WithProvider(&provider{}), opt); err == nil {
			t.Error("invalid option accepted")
		}
	}
	p := &provider{initErr: errors.New("unavailable")}
	e, err := New(WithProvider(p))
	if err != nil {
		t.Fatal(err)
	}
	if got := e.IntValue(t.Context(), "limit", 1, spi.EvalContext{}); got != 1 || p.starts.Load() != 0 {
		t.Fatal("used unstarted client")
	}
	if err := e.OnStart(t.Context()); !errors.Is(err, p.initErr) || p.stops.Load() != 1 {
		t.Fatalf("failed start leaked provider: %v", err)
	}
	if err := e.OnStop(t.Context()); err != nil || p.stops.Load() != 1 {
		t.Fatal("duplicate cleanup")
	}
}

type startingProvider struct {
	provider
	entered chan struct{}
}

func (p *startingProvider) InitWithContext(ctx context.Context, _ openfeature.EvaluationContext) error {
	close(p.entered)
	<-ctx.Done()
	return ctx.Err()
}

func (p *startingProvider) ShutdownWithContext(context.Context) error {
	p.Shutdown()
	return nil
}

func TestOpenFeatureEvaluator_StopCancelsPendingStart(t *testing.T) {
	p := &startingProvider{entered: make(chan struct{})}
	e, err := New(WithProvider(p))
	if err != nil {
		t.Fatal(err)
	}
	owner, cancel := context.WithCancel(t.Context())
	defer cancel()
	var wg sync.WaitGroup
	var startErr error
	wg.Go(func() { startErr = e.OnStart(owner) })
	<-p.entered
	stop, cancelStop := context.WithTimeout(t.Context(), time.Second)
	defer cancelStop()
	escape := time.AfterFunc(2*time.Second, cancel)
	defer escape.Stop()
	if err := e.OnStop(stop); err != nil || stop.Err() != nil {
		t.Errorf("stop blocked behind provider startup: %v", err)
	}
	wg.Wait()
	if !errors.Is(startErr, context.Canceled) || p.stops.Load() != 1 {
		t.Fatalf("canceled start: %v stops=%d", startErr, p.stops.Load())
	}
}

type shutdownCtxProbe struct {
	provider
	gotDeadline atomic.Bool
	gotErr      atomic.Bool
}

func (p *shutdownCtxProbe) InitWithContext(_ context.Context, ec openfeature.EvaluationContext) error {
	return p.Init(ec)
}

func (p *shutdownCtxProbe) ShutdownWithContext(ctx context.Context) error {
	_, ok := ctx.Deadline()
	p.gotDeadline.Store(ok)
	p.gotErr.Store(ctx.Err() != nil)
	p.Shutdown()
	return nil
}

func TestOpenFeatureEvaluator_ShutdownUsesBoundedLiveContext(t *testing.T) {
	p := &shutdownCtxProbe{}
	e, err := New(WithProvider(p))
	if err != nil {
		t.Fatal(err)
	}
	if err := e.OnStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	// Even with a canceled OnStop ctx, api.Shutdown receives a live bounded context.
	_ = e.OnStop(canceled)
	<-e.stopped
	if !p.gotDeadline.Load() || p.gotErr.Load() {
		t.Fatalf("ShutdownWithContext got deadline=%v errNonNil=%v", p.gotDeadline.Load(), p.gotErr.Load())
	}

	p2 := &shutdownCtxProbe{provider: provider{initErr: errors.New("boom")}}
	e2, err := New(WithProvider(p2))
	if err != nil {
		t.Fatal(err)
	}
	if err := e2.OnStart(t.Context()); err == nil {
		t.Fatal("expected init failure")
	}
	if !p2.gotDeadline.Load() || p2.gotErr.Load() {
		t.Fatalf("OnStart failure ShutdownWithContext got deadline=%v errNonNil=%v", p2.gotDeadline.Load(), p2.gotErr.Load())
	}
}
