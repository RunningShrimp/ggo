package sentinelresilience

import (
	"context"
	"errors"
	"math"
	"net/http"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
	"github.com/alibaba/sentinel-golang/core/flow"
)

func limiter(t *testing.T, opts ...Option) *Limiter {
	t.Helper()
	l, err := New(opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := l.OnStop(ctx); err != nil {
			t.Error(err)
		}
	})
	return l
}

func TestLimiter(t *testing.T) {
	spitest.TestLimiter(t, func(t *testing.T) spi.Limiter {
		return limiter(t, WithRules([]*flow.Rule{{Resource: "a", Threshold: 2}, {Resource: "b", Threshold: 2}, {Resource: "contended", Threshold: 2}}))
	})
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component {
		return limiter(t, WithRuleSource(&source{initial: `[{"resource":"a","threshold":1}]`, events: make(chan spi.ConfigEvent)}))
	})
}

type source struct {
	initial string
	events  chan spi.ConfigEvent
	ctx     context.Context
}

func (*source) Name() string                                    { return "test" }
func (s *source) Load(context.Context) (spi.ConfigEvent, error) { return snapshot(s.initial), nil }
func (s *source) Watch(ctx context.Context) (<-chan spi.ConfigEvent, error) {
	s.ctx = ctx
	return s.events, nil
}
func snapshot(data string) spi.ConfigEvent {
	return spi.ConfigEvent{Data: []byte(data), Format: spi.FormatJSON}
}

func TestSentinelRuleReloadRetainsOldOnInvalid(t *testing.T) {
	src := &source{initial: `[{"resource":"orders","threshold":5}]`, events: make(chan spi.ConfigEvent, 2)}
	errs := make(chan error, 4)
	l := limiter(t, WithRuleSource(src), WithOnError(func(err error) { errs <- err }), WithDefaultRetryAfter(2*time.Second))
	if _, _, err := l.Allow(t.Context(), "orders"); err == nil {
		t.Fatal("allowed before initial snapshot")
	}
	if err := l.OnStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ok, _, err := l.Allow(t.Context(), "orders"); !ok || err != nil {
		t.Fatalf("initial rule: %v %v", ok, err)
	}
	src.events <- snapshot(`[{"resource":"orders","threshold":0}]`)
	for _, bad := range []string{`[{"resource":"orders","threshold":5},{"resource":"other","threshold":-1}]`, `[{"resource":"orders","threshold":1,"typo":1}]`, `null`, `[] {}`, `{`} {
		src.events <- snapshot(bad)
		select {
		case err := <-errs:
			if err == nil {
				t.Fatal("invalid snapshot not reported")
			}
		case <-time.After(time.Second):
			t.Fatal("missing invalid rule callback")
		}
		if ok, wait, err := l.Allow(t.Context(), "orders"); ok || wait != 2*time.Second || err != nil {
			t.Fatalf("lost last good rule after %q: %v %v %v", bad, ok, wait, err)
		}
	}
	if err := l.OnStop(t.Context()); err != nil || src.ctx.Err() == nil {
		t.Fatalf("watch not stopped: %v", err)
	}
	if _, _, err := l.Allow(t.Context(), "orders"); err == nil {
		t.Fatal("allowed after stop")
	}
}

func TestSentinelMapsToKindRateLimited429(t *testing.T) {
	l := limiter(t, WithRules([]*flow.Rule{{Resource: "orders", Threshold: 0}}))
	n := 0
	call := l.Middleware()(func(_ context.Context, _ *spi.CallMeta, req any) (any, error) { n++; return req, nil })
	for _, transport := range []string{"http", "grpc", "connect"} {
		_, err := call(t.Context(), &spi.CallMeta{Transport: transport, Operation: "orders"}, nil)
		var ce *contract.Error
		if !errors.As(err, &ce) || ce.Kind() != contract.KindRateLimited || ce.Kind().HTTPStatus() != http.StatusTooManyRequests || ce.Kind().GRPCCode() != "RESOURCE_EXHAUSTED" || n != 0 {
			t.Fatalf("%s: %v calls=%d", transport, err, n)
		}
	}
	got, err := call(t.Context(), &spi.CallMeta{Operation: "other"}, "ok")
	if err != nil || got != "ok" || n != 1 {
		t.Fatalf("unmatched: got %v, %v, calls=%d", got, err, n)
	}
}

func TestRuleIsolationAndCancellation(t *testing.T) {
	rule := &flow.Rule{Resource: "orders", Threshold: 0}
	l := limiter(t, WithRules([]*flow.Rule{rule}))
	rule.Threshold = 5
	other := limiter(t, WithRules([]*flow.Rule{rule}))
	if err := l.ReloadRules([]*flow.Rule{rule, nil}); err == nil {
		t.Fatal("partially valid snapshot accepted")
	}
	if ok, wait, err := l.Allow(t.Context(), "orders"); ok || wait != time.Second || err != nil {
		t.Fatalf("changed rule: %v %v %v", ok, wait, err)
	}
	if ok, _, err := other.Allow(t.Context(), "orders"); !ok || err != nil {
		t.Fatalf("cross-instance block: %v %v", ok, err)
	}
	if err := l.ReloadRules([]*flow.Rule{}); err != nil {
		t.Fatal(err)
	}
	if ok, _, err := l.Allow(t.Context(), "orders"); !ok || err != nil {
		t.Fatalf("rule not removed: %v %v", ok, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if ok, _, err := other.Allow(ctx, "orders"); ok || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v %v", ok, err)
	}
}

func TestInvalidConfiguration(t *testing.T) {
	for _, opt := range []Option{nil, WithRuleSource((*source)(nil)), WithOnError(nil), WithDefaultRetryAfter(0), WithName(" ")} {
		if _, err := New(WithRules([]*flow.Rule{{Resource: "r"}}), opt); err == nil {
			t.Fatal("accepted invalid option")
		}
	}
	for _, r := range []*flow.Rule{nil, {}, {Resource: "r", Threshold: -1}, {Resource: "r", Threshold: math.NaN()}, {Resource: "r", ControlBehavior: 123}} {
		if _, err := New(WithRules([]*flow.Rule{r})); err == nil {
			t.Fatalf("accepted invalid rule: %#v", r)
		}
	}
	if _, err := New(); err == nil {
		t.Fatal("missing rules")
	}
	l := limiter(t, WithRuleSource(&source{initial: "null"}))
	if err := l.OnStart(t.Context()); err == nil {
		t.Fatal("missing snapshot accepted")
	}
}

func TestWatchSurvivesStartupContextCancel(t *testing.T) {
	src := &source{initial: `[{"resource":"orders","threshold":5}]`, events: make(chan spi.ConfigEvent, 1)}
	l := limiter(t, WithRuleSource(src))
	startCtx, cancel := context.WithCancel(t.Context())
	if err := l.OnStart(startCtx); err != nil {
		t.Fatal(err)
	}
	cancel()
	if src.ctx.Err() != nil {
		t.Fatalf("watch context canceled when OnStart context ended: %v", src.ctx.Err())
	}
	src.events <- snapshot(`[{"resource":"orders","threshold":0}]`)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		ok, _, err := l.Allow(t.Context(), "orders")
		if err == nil && !ok {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("rule update was not applied after startup context canceled")
}

func TestReloadRulesDoesNotLeakKnownKeysOnFailure(t *testing.T) {
	l := limiter(t, WithRules([]*flow.Rule{{Resource: "seed", Threshold: 1}}))
	if err := l.ReloadRules([]*flow.Rule{{Resource: "bad", Threshold: -1}}); err == nil {
		t.Fatal("expected invalid rule rejected")
	}
	tooMany := make([]*flow.Rule, maxResources)
	for i := range tooMany {
		tooMany[i] = &flow.Rule{Resource: string(rune('A'+i%26)) + string(rune('0'+i/26)), Threshold: 1}
	}
	if err := l.ReloadRules(tooMany); err == nil {
		t.Fatal("expected resource limit error")
	}
	if len(l.known) != 1 || !l.known["seed"] {
		t.Fatalf("unexpected known keys: %v", l.known)
	}
}
