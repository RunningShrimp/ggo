// Package openfeatureflags adapts an isolated OpenFeature API to spi.FlagEvaluator.
// Each Evaluator owns its provider from OnStart through OnStop. Providers should
// respect cancellation so their work can drain before the shutdown deadline.
package openfeatureflags

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/open-feature/go-sdk/openfeature"
	"github.com/open-feature/go-sdk/openfeature/isolated"
)

var (
	_ spi.FlagEvaluator = (*Evaluator)(nil)
	_ host.Component    = (*Evaluator)(nil)
	_ host.Starter      = (*Evaluator)(nil)
	_ host.Stopper      = (*Evaluator)(nil)
)

type config struct {
	domain   string
	provider openfeature.FeatureProvider
	timeout  time.Duration
	logger   *slog.Logger
}
type Option func(*config) error

func WithDomain(domain string) Option {
	return func(c *config) error { c.domain = domain; return nil }
}

func WithProvider(p openfeature.FeatureProvider) Option {
	return func(c *config) error { c.provider = p; return nil }
}

func WithEvalTimeout(d time.Duration) Option {
	return func(c *config) error { c.timeout = d; return nil }
}

func WithLogger(l *slog.Logger) Option {
	return func(c *config) error { c.logger = l; return nil }
}

type Evaluator struct {
	config
	start    sync.Mutex
	api      *openfeature.EvaluationAPI
	life     context.Context
	cancel   context.CancelFunc
	stopped  chan struct{}
	shutdown sync.WaitGroup
	stopErr  error

	mu       sync.Mutex
	client   *openfeature.Client
	active   sync.WaitGroup
	slots    chan struct{}
	nextWarn atomic.Int64
}

func New(opts ...Option) (*Evaluator, error) {
	c := config{domain: "ggo", timeout: 100 * time.Millisecond, logger: slog.Default()}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("openfeature: nil option")
		}
		if err := opt(&c); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(c.domain) == "" || contract.IsNil(c.provider) || c.timeout <= 0 || c.logger == nil {
		return nil, errors.New("openfeature: invalid domain, provider, timeout or logger")
	}
	life, cancel := context.WithCancel(context.Background())
	return &Evaluator{config: c, life: life, cancel: cancel, stopped: make(chan struct{}), slots: make(chan struct{}, 64)}, nil
}

func (e *Evaluator) Name() string { return "openfeature:" + e.domain }

func (e *Evaluator) OnStart(ctx context.Context) error {
	e.start.Lock()
	defer e.start.Unlock()
	if e.life.Err() != nil {
		return errors.New("openfeature: stopped")
	}
	if e.api != nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	api := isolated.NewAPI()
	domain := openfeature.WithDomain(e.domain)
	initCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	detach := context.AfterFunc(e.life, cancel)
	defer detach()
	if err := api.SetProviderAndWait(initCtx, e.provider, domain); err != nil {
		shutdownCtx, shutdownCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer shutdownCancel()
		return errors.Join(err, api.Shutdown(shutdownCtx))
	}
	e.api = api
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.life.Err(); err != nil {
		return err
	}
	e.client = api.NewClient(domain)
	return nil
}

func (e *Evaluator) OnStop(ctx context.Context) error {
	e.mu.Lock()
	if e.life.Err() == nil {
		e.cancel()
		e.client = nil
		// Wait in a single owned goroutine so an uncooperative provider cannot
		// block the host or race a shutdown with a still-running evaluation.
		e.shutdown.Go(func() {
			defer close(e.stopped)
			defer func() {
				if recover() != nil {
					e.stopErr = errors.New("openfeature: shutdown panic")
				}
			}()
			e.active.Wait()
			e.start.Lock()
			api := e.api
			e.start.Unlock()
			if api != nil {
				shutdownCtx, shutdownCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer shutdownCancel()
				e.stopErr = api.Shutdown(shutdownCtx)
			}
		})
	}
	e.mu.Unlock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-e.stopped:
		e.shutdown.Wait()
		return e.stopErr
	}
}

func evaluationContext(ctx context.Context, in spi.EvalContext) openfeature.EvaluationContext {
	if in.Tenant == "" {
		in.Tenant = contract.TenantFromContext(ctx)
	}
	if in.Subject == "" {
		p, _ := contract.PrincipalFromContext(ctx)
		in.Subject = p.Subject
	}
	if in.TargetingKey == "" {
		in.TargetingKey = in.Subject
	}
	attrs := make(map[string]any, len(in.Attributes)+2)
	maps.Copy(attrs, in.Attributes)
	delete(attrs, openfeature.TargetingKey)
	attrs["tenant"], attrs["subject"] = in.Tenant, in.Subject
	return openfeature.NewEvaluationContext(in.TargetingKey, attrs)
}

// Reserve a slot until the SDK actually returns, including after caller timeout.
func (e *Evaluator) dispatch(call func(*openfeature.Client)) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	client := e.client
	if client == nil || len(e.slots) == cap(e.slots) {
		return false
	}
	e.slots <- struct{}{}
	e.active.Go(func() {
		defer func() {
			_ = recover()
			<-e.slots
		}()
		call(client)
	})
	return true
}

func evaluate[T any](e *Evaluator, ctx context.Context, flag string, fallback T, in spi.EvalContext,
	resolve func(*openfeature.Client, context.Context, string, T, openfeature.EvaluationContext, ...openfeature.Option) (T, error)) T {
	ctx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()
	stop := context.AfterFunc(e.life, cancel)
	defer stop()
	result := make(chan T, 1)
	ec := evaluationContext(ctx, in)
	if ctx.Err() == nil && e.dispatch(func(c *openfeature.Client) {
		defer close(result)
		if value, err := resolve(c, ctx, flag, fallback, ec); err == nil {
			result <- value
		}
	}) {
		select {
		case <-ctx.Done():
		case value, ok := <-result:
			if ok && ctx.Err() == nil {
				return value
			}
		}
	}
	// One warning per evaluator per second. Avoid arbitrary provider messages
	// and evaluation attributes, which may include identity data.
	now, next := time.Now().UnixNano(), e.nextWarn.Load()
	if now >= next && e.nextWarn.CompareAndSwap(next, now+int64(time.Second)) {
		e.logger.WarnContext(ctx, "OpenFeature evaluation returned default", "domain", e.domain, "flag", flag)
	}
	return fallback
}

func (e *Evaluator) BoolValue(ctx context.Context, flag string, d bool, in spi.EvalContext) bool {
	return evaluate(e, ctx, flag, d, in, (*openfeature.Client).BooleanValue)
}

func (e *Evaluator) StringValue(ctx context.Context, flag string, d string, in spi.EvalContext) string {
	return evaluate(e, ctx, flag, d, in, (*openfeature.Client).StringValue)
}

func (e *Evaluator) IntValue(ctx context.Context, flag string, d int64, in spi.EvalContext) int64 {
	return evaluate(e, ctx, flag, d, in, (*openfeature.Client).IntValue)
}
