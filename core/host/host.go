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
	"slices"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
)

const (
	defaultShutdownTimeout = 30 * time.Second
	fallbackStopGrace      = 5 * time.Second
)

// Option configures a Host.
type Option func(*Host) error

// WithComponents registers lifecycle-managed Components.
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

// WithTransports registers network or worker Transports ordered by TransportRole during drain.
func WithTransports(ts ...Transport) Option {
	return func(h *Host) error {
		for _, t := range ts {
			if contract.IsNil(t) || t.Name() == "" {
				return errors.New("host: transport must be non-nil with a non-empty name")
			}
			if r := t.Role(); r != RoleEntry && r != RoleWorker && r != RoleAdmin {
				return fmt.Errorf("host: transport %q must declare a valid TransportRole", t.Name())
			}
			h.transports = append(h.transports, t)
		}
		return nil
	}
}

// WithConfigSource configures the initial and watched ConfigSource.
func WithConfigSource(src spi.ConfigSource) Option {
	set := func(h *Host) { h.configSource = src }
	return contract.CheckedOption(!contract.IsNil(src), "host: config source must not be nil", set)
}

// WithConfigHandler registers the callback invoked for initial and reloaded config events.
func WithConfigHandler(fn func(context.Context, spi.ConfigEvent) error) Option {
	return contract.CheckedOption(fn != nil, "host: config handler must not be nil", func(h *Host) { h.onConfig = fn })
}

// WithRegistry configures service registration using a cloned copy of inst.
func WithRegistry(reg spi.Registry, inst spi.ServiceInstance) Option {
	return contract.CheckedOption(!contract.IsNil(reg), "host: registry must not be nil", func(h *Host) {
		inst.Endpoints, inst.Metadata = slices.Clone(inst.Endpoints), maps.Clone(inst.Metadata)
		h.registry, h.instance = reg, inst
	})
}

// WithShutdownTimeout sets the shared shutdown deadline across Phases 5 and 6.
func WithShutdownTimeout(d time.Duration) Option {
	set := func(h *Host) { h.shutdownTimeout = d }
	return contract.CheckedOption(d > 0, "host: shutdown timeout must be positive", set)
}

// WithDrainDelay waits between deregistration and draining transports.
func WithDrainDelay(d time.Duration) Option {
	return contract.CheckedOption(d >= 0, "host: drain delay must not be negative", func(h *Host) { h.drainDelay = d })
}

// WithLogger sets the Host logger.
func WithLogger(l *slog.Logger) Option {
	return contract.CheckedOption(l != nil, "host: logger must not be nil", func(h *Host) { h.logger = l })
}

// WithHealthRunner supplies a custom HealthRunner, overriding WithHealthOptions.
func WithHealthRunner(hr *HealthRunner) Option {
	return contract.CheckedOption(hr != nil, "host: health runner must not be nil", func(h *Host) { h.health = hr })
}

// WithHealthOptions customizes the default HealthRunner created by New while
// keeping automatic registration of HealthChecker components and transports.
func WithHealthOptions(opts ...HealthOption) Option {
	return func(h *Host) error {
		for i, opt := range opts {
			if opt == nil {
				return fmt.Errorf("host: health option[%d] is nil", i)
			}
		}
		h.healthOpts = append(h.healthOpts, opts...)
		return nil
	}
}

// WithSignalChannel overrides the OS signal channel monitored during Run.
func WithSignalChannel(ch <-chan os.Signal) Option {
	return contract.CheckedOption(ch != nil, "host: signal channel must not be nil", func(h *Host) { h.sigCh = ch })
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
	healthOpts      []HealthOption
	logger          *slog.Logger
	shutdownTimeout time.Duration
	drainDelay      time.Duration
	sigCh           <-chan os.Signal
	started, ready  atomic.Bool
}

// New constructs a Host, checking for duplicate names and initializing a HealthRunner.
func New(opts ...Option) (*Host, error) {
	h := &Host{logger: slog.Default(), shutdownTimeout: defaultShutdownTimeout}
	if err := WithSuite(opts)(h); err != nil {
		return nil, err
	}
	all := make([]Component, 0, len(h.components)+len(h.transports))
	all = append(all, h.components...)
	for _, t := range h.transports {
		all = append(all, t)
	}
	seen := make(map[string]bool, len(all))
	for _, c := range all {
		if seen[c.Name()] {
			return nil, fmt.Errorf("host: duplicate name %q", c.Name())
		}
		seen[c.Name()] = true
	}
	if h.health == nil {
		hrOpts := append([]HealthOption{WithHealthLogger(h.logger), WithHealthComponents(all...)}, h.healthOpts...)
		hr, err := NewHealthRunner(hrOpts...)
		if err != nil {
			return nil, err
		}
		h.health = hr
	}
	return h, nil
}

// Ready reports whether the Host has passed initial health checks and is serving.
func (h *Host) Ready() bool { return h.ready.Load() }

// HealthRunner returns the Host's HealthRunner.
func (h *Host) HealthRunner() *HealthRunner { return h.health }

type namedStopper struct {
	name string
	st   Stopper
}

// Run executes the 6-phase lifecycle and blocks until shutdown completes.
func (h *Host) Run(ctx context.Context) error {
	if ctx == nil {
		return errors.New("host: nil context")
	}
	if !h.started.CompareAndSwap(false, true) {
		return errors.New("host: Run already called")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	compCtx, cancelComp := context.WithCancel(context.WithoutCancel(ctx))
	defer cancelComp()
	startCtx, cancelStart := context.WithCancel(ctx)

	sigCh := h.sigCh
	if sigCh == nil {
		ch := make(chan os.Signal, 2)
		signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM)
		defer signal.Stop(ch)
		sigCh = ch
	}

	startDone := make(chan struct{})
	var sigWG sync.WaitGroup
	var stopOnce sync.Once
	stopStartWatch := func() { stopOnce.Do(func() { close(startDone) }); sigWG.Wait() }
	defer func() { stopStartWatch(); cancelStart() }()
	sigWG.Go(func() {
		defer func() {
			if rec := recover(); rec != nil {
				h.logger.ErrorContext(compCtx, "startup signal watcher panic", "panic", rec)
			}
		}()
		select {
		case <-startDone:
		case <-ctx.Done():
		case sig, ok := <-sigCh:
			if ok {
				h.logger.Info("shutdown signal received during startup", "signal", sig.String())
				cancelStart()
			}
		}
	})

	// Phase 1: Config.
	configCh, err := h.initConfig(startCtx, compCtx)
	if err != nil {
		return err
	}
	if err := startCtx.Err(); err != nil {
		return err
	}

	// Phase 2: Components.
	var draining atomic.Bool
	started := make([]namedStopper, 0, len(h.components))
	fail := func(cause error, bound []Transport, wg *sync.WaitGroup, ch <-chan error) error {
		return h.failStart(ctx, cause, bound, started, wg, ch, &draining, cancelComp)
	}
	for _, c := range h.components {
		if err := startCtx.Err(); err != nil {
			return fail(err, nil, nil, nil)
		}
		if s, ok := c.(Starter); ok {
			if err := s.OnStart(startCtx); err != nil {
				return fail(fmt.Errorf("host: start %s: %w", c.Name(), err), nil, nil, nil)
			}
		}
		if st, ok := c.(Stopper); ok {
			started = append(started, namedStopper{name: c.Name(), st: st})
		}
	}

	// Phase 3: Bind all Transports, then launch Serve goroutines.
	bound := make([]Transport, 0, len(h.transports))
	inst := h.instance
	inst.Endpoints, inst.Metadata = slices.Clone(h.instance.Endpoints), maps.Clone(h.instance.Metadata)
	for _, t := range h.transports {
		if err := startCtx.Err(); err != nil {
			return fail(err, bound, nil, nil)
		}
		addr, err := t.Bind(startCtx)
		if err != nil {
			return fail(fmt.Errorf("host: bind %s: %w", t.Name(), err), bound, nil, nil)
		}
		bound = append(bound, t)
		if t.Role() == RoleEntry && addr.Addr != "" {
			for k, v := range addr.Metadata {
				if inst.Metadata == nil {
					inst.Metadata = make(map[string]string)
				}
				key := "endpoint." + k
				if addr.Protocol != "" {
					key = "endpoint." + addr.Protocol + "." + k
				}
				if _, ok := inst.Metadata[key]; !ok {
					inst.Metadata[key] = v
				}
			}
			if len(h.instance.Endpoints) == 0 {
				ep := addr.Addr
				if addr.Protocol != "" {
					ep = addr.Protocol + "://" + ep
				}
				inst.Endpoints = append(inst.Endpoints, ep)
			}
		}
	}

	serveErrCh := make(chan error, len(h.transports))
	var serveWG sync.WaitGroup
	if configCh != nil {
		serveWG.Go(func() {
			defer func() {
				if rec := recover(); rec != nil {
					h.logger.ErrorContext(compCtx, "config watcher panic", "panic", rec, "stack", string(debug.Stack()))
				}
			}()
			h.watchConfig(compCtx, configCh)
		})
	}
	for _, tr := range h.transports {
		serveWG.Go(func() {
			defer func() {
				if rec := recover(); rec != nil {
					h.logger.ErrorContext(compCtx, "transport serve panic",
						"transport", tr.Name(), "panic", rec, "stack", string(debug.Stack()))
					serveErrCh <- fmt.Errorf("host: serve %s panicked", tr.Name())
				}
			}()
			err := tr.Serve(compCtx)
			if err != nil && !errors.Is(err, context.Canceled) {
				serveErrCh <- fmt.Errorf("host: serve %s: %w", tr.Name(), err)
			} else if err == nil && compCtx.Err() == nil && !draining.Load() {
				serveErrCh <- fmt.Errorf("host: serve %s exited unexpectedly", tr.Name())
			}
		})
	}

	// Phase 4: HealthRunner OK -> ready=true -> Registry.Register.
	if !h.health.Check(startCtx).Ready {
		if err := startCtx.Err(); err != nil {
			return fail(err, bound, &serveWG, serveErrCh)
		}
		return fail(errors.New("host: initial health check failed"), bound, &serveWG, serveErrCh)
	}
	select {
	case err := <-serveErrCh:
		return fail(err, bound, &serveWG, serveErrCh)
	default:
	}
	if err := startCtx.Err(); err != nil {
		return fail(err, bound, &serveWG, serveErrCh)
	}
	h.ready.Store(true)
	if h.registry != nil {
		if err := h.registry.Register(startCtx, inst); err != nil {
			h.ready.Store(false)
			return fail(fmt.Errorf("host: register: %w", err), bound, &serveWG, serveErrCh)
		}
	}

	// Serving: wait for cancellation, signal, or unexpected Serve failure.
	var errs []error
	stopStartWatch()
	if startCtx.Err() == nil {
		cancelStart()
		for {
			select {
			case <-ctx.Done():
				goto shutdown
			case sig, ok := <-sigCh:
				if !ok {
					sigCh = nil
					continue
				}
				h.logger.Info("shutdown signal received", "signal", sig.String())
				goto shutdown
			case err := <-serveErrCh:
				errs = append(errs, err)
				goto shutdown
			}
		}
	}
shutdown:

	// Phase 5: Single shared shutdown deadline.
	drainCtx, cancelDrain := context.WithTimeout(context.WithoutCancel(ctx), h.shutdownTimeout)
	defer cancelDrain()

	h.ready.Store(false)
	if h.registry != nil {
		if err := h.registry.Deregister(drainCtx, inst); err != nil {
			errs = append(errs, fmt.Errorf("host: deregister: %w", err))
		}
	}
	if h.drainDelay > 0 {
		timer := time.NewTimer(h.drainDelay)
	delayLoop:
		for {
			select {
			case <-timer.C:
				break delayLoop
			case sig, ok := <-sigCh:
				if !ok {
					sigCh = nil
					continue
				}
				h.logger.Warn("second signal received during drain delay, proceeding immediately", "signal", sig.String())
				break delayLoop
			case <-drainCtx.Done():
				break delayLoop
			}
		}
		timer.Stop()
	}
	draining.Store(true)
	errs = append(errs, drainByRole(drainCtx, h.transports, "host: drain")...)

	// Phase 6: cancel compCtx -> wait Serve goroutines -> reverse OnStop.
	errs = append(errs, stopAndWait(drainCtx, h.shutdownTimeout, started, &serveWG, cancelComp)...)
	return drainServeErrs(errs, serveErrCh)
}

func (h *Host) initConfig(startCtx, watchCtx context.Context) (<-chan spi.ConfigEvent, error) {
	if h.configSource == nil {
		return nil, nil
	}
	ev, err := h.configSource.Load(startCtx)
	if err != nil {
		return nil, fmt.Errorf("host: load config %s: %w", h.configSource.Name(), err)
	}
	if h.onConfig == nil {
		return nil, nil
	}
	if err := h.onConfig(startCtx, ev); err != nil {
		return nil, fmt.Errorf("host: apply config %s: %w", h.configSource.Name(), err)
	}
	if err := startCtx.Err(); err != nil {
		return nil, err
	}
	return h.configSource.Watch(watchCtx)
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
			func() {
				defer func() {
					if rec := recover(); rec != nil {
						h.logger.ErrorContext(ctx, "config reload panicked",
							"source", h.configSource.Name(), "panic", rec, "stack", string(debug.Stack()))
					}
				}()
				if err := h.onConfig(ctx, ev); err != nil {
					h.logger.ErrorContext(ctx, "config reload failed", "source", h.configSource.Name(), "err", err)
				}
			}()
		}
	}
}

func (h *Host) failStart(ctx context.Context, cause error, bound []Transport, started []namedStopper,
	serveWG *sync.WaitGroup, serveErrCh <-chan error, draining *atomic.Bool, cancelComp context.CancelFunc) error {
	rbCtx, cancelRB := context.WithTimeout(context.WithoutCancel(ctx), h.shutdownTimeout)
	defer cancelRB()
	draining.Store(true)
	errs := []error{cause}
	errs = append(errs, drainByRole(rbCtx, bound, "host: rollback drain")...)
	errs = append(errs, stopAndWait(rbCtx, h.shutdownTimeout, started, serveWG, cancelComp)...)
	return drainServeErrs(errs, serveErrCh)
}

func drainByRole(ctx context.Context, transports []Transport, prefix string) []error {
	var errs []error
	for _, role := range [3]TransportRole{RoleEntry, RoleWorker, RoleAdmin} {
		for i := len(transports) - 1; i >= 0; i-- {
			if t := transports[i]; t.Role() == role {
				if err := t.Drain(ctx); err != nil {
					errs = append(errs, fmt.Errorf("%s %s: %w", prefix, t.Name(), err))
				}
			}
		}
	}
	return errs
}

func drainServeErrs(errs []error, ch <-chan error) error {
	for ch != nil {
		select {
		case err := <-ch:
			errs = append(errs, err)
		default:
			ch = nil
		}
	}
	return errors.Join(errs...)
}

func stopAndWait(ctx context.Context, shutdownTimeout time.Duration, started []namedStopper,
	serveWG *sync.WaitGroup, cancelComp context.CancelFunc) []error {
	cancelComp()
	var errs []error
	if serveWG != nil {
		done := make(chan struct{})
		go func() { serveWG.Wait(); close(done) }()
		select {
		case <-done:
		case <-ctx.Done():
			errs = append(errs, fmt.Errorf("host: wait serve: %w", ctx.Err()))
		}
	}
	stopCtx := ctx
	if ctx.Err() != nil {
		grace := min(fallbackStopGrace, shutdownTimeout)
		var cancel context.CancelFunc
		stopCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), grace)
		defer cancel()
	}
	for i := len(started) - 1; i >= 0; i-- {
		if err := started[i].st.OnStop(stopCtx); err != nil {
			errs = append(errs, fmt.Errorf("host: stop component %s: %w", started[i].name, err))
		}
	}
	return errs
}
