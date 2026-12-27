package host

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/signal"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
)

const defaultShutdownTimeout = 30 * time.Second

// Option configures a Host.
type Option func(*Host) error

func checkedOption[T any](ok bool, msg string, fn func(*T)) func(*T) error {
	return func(h *T) error {
		if !ok {
			return errors.New(msg)
		}
		fn(h)
		return nil
	}
}

func WithComponents(cs ...Component) Option {
	return func(h *Host) error {
		for _, c := range cs {
			if contract.IsNil(c) || c.Name() == "" {
				return errors.New("host: component must be non-nil with a non-empty name")
			}
			h.components = append(h.components, c)
		}
		return nil
	}
}

func WithTransports(ts ...Transport) Option {
	return func(h *Host) error {
		for _, t := range ts {
			if contract.IsNil(t) || t.Name() == "" {
				return errors.New("host: transport must be non-nil with a non-empty name")
			}
			if t.Role() == RoleUnknown {
				return fmt.Errorf("host: transport %q must declare a non-zero TransportRole", t.Name())
			}
			h.transports = append(h.transports, t)
		}
		return nil
	}
}

func WithConfigSource(src spi.ConfigSource) Option {
	return checkedOption(!contract.IsNil(src), "host: config source must not be nil", func(h *Host) { h.configSource = src })
}
func WithConfigHandler(fn func(context.Context, spi.ConfigEvent) error) Option {
	return checkedOption(fn != nil, "host: config handler must not be nil", func(h *Host) { h.onConfig = fn })
}
func WithRegistry(reg spi.Registry, inst spi.ServiceInstance) Option {
	return checkedOption(!contract.IsNil(reg), "host: registry must not be nil", func(h *Host) { h.registry, h.instance = reg, inst })
}
func WithShutdownTimeout(d time.Duration) Option {
	return checkedOption(d > 0, "host: shutdown timeout must be positive", func(h *Host) { h.shutdownTimeout = d })
}
func WithDrainDelay(d time.Duration) Option {
	return checkedOption(d >= 0, "host: drain delay must not be negative", func(h *Host) { h.drainDelay = d })
}
func WithLogger(l *slog.Logger) Option {
	return checkedOption(l != nil, "host: logger must not be nil", func(h *Host) { h.logger = l })
}
func WithHealthRunner(hr *HealthRunner) Option {
	return checkedOption(hr != nil, "host: health runner must not be nil", func(h *Host) { h.health = hr })
}
func WithSignalChannel(ch <-chan os.Signal) Option {
	return checkedOption(ch != nil, "host: signal channel must not be nil", func(h *Host) { h.sigCh = ch })
}

// Host orchestrates the 6-phase lifecycle with decoupled compCtx and a single shutdown deadline.
type Host struct {
	configSource    spi.ConfigSource
	onConfig        func(context.Context, spi.ConfigEvent) error
	components      []Component
	transports      []Transport
	registry        spi.Registry
	instance        spi.ServiceInstance
	health          *HealthRunner
	logger          *slog.Logger
	shutdownTimeout time.Duration
	drainDelay      time.Duration
	sigCh           <-chan os.Signal
	ready           atomic.Bool
}

func New(opts ...Option) (*Host, error) {
	h := &Host{logger: slog.Default(), shutdownTimeout: defaultShutdownTimeout}
	if err := WithSuite(opts)(h); err != nil {
		return nil, err
	}
	seen := make(map[string]struct{}, len(h.components)+len(h.transports))
	hrOpts := []HealthOption{WithHealthLogger(h.logger), WithHealthComponents(h.components...)}
	for _, c := range h.components {
		if _, dup := seen[c.Name()]; dup {
			return nil, fmt.Errorf("host: duplicate name %q", c.Name())
		}
		seen[c.Name()] = struct{}{}
	}
	for _, t := range h.transports {
		if _, dup := seen[t.Name()]; dup {
			return nil, fmt.Errorf("host: duplicate name %q", t.Name())
		}
		seen[t.Name()] = struct{}{}
		hrOpts = append(hrOpts, WithHealthComponents(t))
	}
	if h.health == nil {
		hr, err := NewHealthRunner(hrOpts...)
		if err != nil {
			return nil, err
		}
		h.health = hr
	}
	return h, nil
}

func (h *Host) Ready() bool                 { return h.ready.Load() }
func (h *Host) HealthRunner() *HealthRunner { return h.health }

// Run executes the 6-phase lifecycle and blocks until shutdown completes.
func (h *Host) Run(ctx context.Context) error {
	compCtx, cancelComp := context.WithCancel(context.WithoutCancel(ctx))

	sigCh := h.sigCh
	if sigCh == nil {
		ch := make(chan os.Signal, 2)
		signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
		defer signal.Stop(ch)
		sigCh = ch
	}

	// Phase 1: Config.
	configCh, err := h.initConfig(compCtx)
	if err != nil {
		cancelComp()
		return err
	}

	// Phase 2: Components.
	started := make([]Stopper, 0, len(h.components))
	for _, c := range h.components {
		if s, ok := c.(Starter); ok {
			if err := s.OnStart(compCtx); err != nil {
				return h.failStart(ctx, fmt.Errorf("host: start %s: %w", c.Name(), err), nil, started, nil, cancelComp)
			}
		}
		if st, ok := c.(Stopper); ok {
			started = append(started, st)
		}
	}

	// Phase 3: Bind all Transports, then launch Serve goroutines.
	bound := make([]Transport, 0, len(h.transports))
	inst := h.instance
	inst.Metadata = maps.Clone(h.instance.Metadata)
	for _, t := range h.transports {
		addr, err := t.Bind(compCtx)
		if err != nil {
			return h.failStart(ctx, fmt.Errorf("host: bind %s: %w", t.Name(), err), bound, started, nil, cancelComp)
		}
		bound = append(bound, t)
		if len(h.instance.Endpoints) == 0 && t.Role() == RoleEntry && addr.Addr != "" {
			for k, v := range addr.Metadata {
				if inst.Metadata == nil {
					inst.Metadata = make(map[string]string)
				}
				key := "endpoint." + addr.Protocol + "." + k
				if _, ok := inst.Metadata[key]; !ok {
					inst.Metadata[key] = v
				}
			}
			if addr.Protocol != "" {
				inst.Endpoints = append(inst.Endpoints, addr.Protocol+"://"+addr.Addr)
			} else {
				inst.Endpoints = append(inst.Endpoints, addr.Addr)
			}
		}
	}

	serveErrCh := make(chan error, len(h.transports))
	var serveWG sync.WaitGroup
	if configCh != nil {
		serveWG.Go(func() { h.watchConfig(compCtx, configCh) })
	}
	for _, t := range h.transports {
		serveWG.Add(1)
		go func(tr Transport) {
			defer serveWG.Done()
			defer func() {
				if rec := recover(); rec != nil {
					h.logger.ErrorContext(compCtx, "transport serve panic",
						"transport", tr.Name(), "panic", rec, "stack", string(debug.Stack()))
					serveErrCh <- fmt.Errorf("host: serve %s panicked", tr.Name())
				}
			}()
			if err := tr.Serve(compCtx); err != nil && !errors.Is(err, context.Canceled) {
				serveErrCh <- fmt.Errorf("host: serve %s: %w", tr.Name(), err)
			}
		}(t)
	}

	// Phase 4: HealthRunner OK -> ready=true -> Registry.Register.
	if !h.health.Check(compCtx).Ready {
		return h.failStart(ctx, errors.New("host: initial health check failed"), bound, started, &serveWG, cancelComp)
	}
	h.ready.Store(true)

	var registered bool
	if h.registry != nil {
		if err := h.registry.Register(compCtx, inst); err != nil {
			h.ready.Store(false)
			return h.failStart(ctx, fmt.Errorf("host: register: %w", err), bound, started, &serveWG, cancelComp)
		}
		registered = true
	}

	// Serving: wait for cancellation, signal, or unexpected Serve failure.
	var errs []error
	select {
	case <-ctx.Done():
	case sig := <-sigCh:
		h.logger.Info("shutdown signal received", "signal", sig.String())
	case err := <-serveErrCh:
		errs = append(errs, err)
	}

	// Phase 5: Single shared shutdown deadline.
	drainCtx, cancelDrain := context.WithDeadline(context.WithoutCancel(ctx), time.Now().Add(h.shutdownTimeout))
	defer cancelDrain()

	h.ready.Store(false)
	if registered {
		if err := h.registry.Deregister(drainCtx, inst); err != nil {
			errs = append(errs, fmt.Errorf("host: deregister: %w", err))
		}
	}
	if h.drainDelay > 0 {
		timer := time.NewTimer(h.drainDelay)
		select {
		case <-timer.C:
		case sig := <-sigCh:
			timer.Stop()
			h.logger.Warn("second signal received during drain delay, proceeding immediately", "signal", sig.String())
		case <-drainCtx.Done():
			timer.Stop()
		}
	}
	for _, role := range [3]TransportRole{RoleEntry, RoleWorker, RoleAdmin} {
		for i := len(h.transports) - 1; i >= 0; i-- {
			if t := h.transports[i]; t.Role() == role {
				if err := t.Drain(drainCtx); err != nil {
					errs = append(errs, fmt.Errorf("host: drain %s: %w", t.Name(), err))
				}
			}
		}
	}

	// Phase 6: cancel compCtx -> reverse OnStop -> wait Serve goroutines.
	errs = append(errs, stopAndWait(drainCtx, started, &serveWG, cancelComp)...)
	for {
		select {
		case err := <-serveErrCh:
			errs = append(errs, err)
		default:
			return errors.Join(errs...)
		}
	}
}

func (h *Host) initConfig(ctx context.Context) (<-chan spi.ConfigEvent, error) {
	if h.configSource == nil {
		return nil, nil
	}
	ev, err := h.configSource.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("host: load config %s: %w", h.configSource.Name(), err)
	}
	if h.onConfig == nil {
		return nil, nil
	}
	if err := h.onConfig(ctx, ev); err != nil {
		return nil, fmt.Errorf("host: apply config %s: %w", h.configSource.Name(), err)
	}
	return h.configSource.Watch(ctx)
}
func (h *Host) watchConfig(ctx context.Context, ch <-chan spi.ConfigEvent) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if err := h.onConfig(ctx, ev); err != nil {
				h.logger.ErrorContext(ctx, "config reload failed", "source", h.configSource.Name(), "err", err)
			}
		}
	}
}
func (h *Host) failStart(ctx context.Context, cause error, bound []Transport, started []Stopper, serveWG *sync.WaitGroup, cancelComp context.CancelFunc) error {
	rbCtx, cancelRB := context.WithTimeout(context.WithoutCancel(ctx), h.shutdownTimeout)
	defer cancelRB()
	errs := []error{cause}
	for i := len(bound) - 1; i >= 0; i-- {
		if err := bound[i].Drain(rbCtx); err != nil {
			errs = append(errs, fmt.Errorf("host: rollback drain %s: %w", bound[i].Name(), err))
		}
	}
	return errors.Join(append(errs, stopAndWait(rbCtx, started, serveWG, cancelComp)...)...)
}
func stopAndWait(ctx context.Context, started []Stopper, serveWG *sync.WaitGroup, cancelComp context.CancelFunc) []error {
	cancelComp()
	var errs []error
	for i := len(started) - 1; i >= 0; i-- {
		if err := started[i].OnStop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("host: stop component: %w", err))
		}
	}
	if serveWG != nil {
		done := make(chan struct{})
		go func() { serveWG.Wait(); close(done) }()
		select {
		case <-done:
		case <-ctx.Done():
			errs = append(errs, fmt.Errorf("host: wait serve: %w", ctx.Err()))
		}
	}
	return errs
}
