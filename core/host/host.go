package host

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
)

const defaultShutdownTimeout = 30 * time.Second

// Option configures a Host.
type Option func(*Host) error

func WithComponents(cs ...Component) Option {
	return func(h *Host) error {
		for _, c := range cs {
			if isNilValue(c) || c.Name() == "" {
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
			if isNilValue(t) || t.Name() == "" {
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
	return func(h *Host) error {
		if isNilValue(src) {
			return errors.New("host: config source must not be nil")
		}
		h.configSource = src
		return nil
	}
}

func WithRegistry(reg spi.Registry, inst spi.ServiceInstance) Option {
	return func(h *Host) error {
		if isNilValue(reg) {
			return errors.New("host: registry must not be nil")
		}
		h.registry, h.instance = reg, inst
		return nil
	}
}

func WithShutdownTimeout(d time.Duration) Option {
	return func(h *Host) error {
		if d <= 0 {
			return errors.New("host: shutdown timeout must be positive")
		}
		h.shutdownTimeout = d
		return nil
	}
}

func WithDrainDelay(d time.Duration) Option {
	return func(h *Host) error {
		if d < 0 {
			return errors.New("host: drain delay must not be negative")
		}
		h.drainDelay = d
		return nil
	}
}

func WithLogger(l *slog.Logger) Option {
	return func(h *Host) error {
		if l == nil {
			return errors.New("host: logger must not be nil")
		}
		h.logger = l
		return nil
	}
}

func WithHealthRunner(hr *HealthRunner) Option {
	return func(h *Host) error {
		if hr == nil {
			return errors.New("host: health runner must not be nil")
		}
		h.health = hr
		return nil
	}
}

func WithSignalChannel(ch <-chan os.Signal) Option {
	return func(h *Host) error {
		if ch == nil {
			return errors.New("host: signal channel must not be nil")
		}
		h.sigCh = ch
		return nil
	}
}

// Host orchestrates the 6-phase lifecycle with decoupled compCtx and a single shutdown deadline.
type Host struct {
	configSource    spi.ConfigSource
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
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("host: nil option")
		}
		if err := opt(h); err != nil {
			return nil, err
		}
	}
	seen := make(map[string]struct{}, len(h.components)+len(h.transports))
	all := make([]Component, 0, len(h.components)+len(h.transports))
	all = append(all, h.components...)
	for _, t := range h.transports {
		all = append(all, t)
	}
	for _, c := range all {
		if _, dup := seen[c.Name()]; dup {
			return nil, fmt.Errorf("host: duplicate name %q", c.Name())
		}
		seen[c.Name()] = struct{}{}
	}
	if h.health == nil {
		hr, err := NewHealthRunner(WithHealthComponents(all...), WithHealthLogger(h.logger))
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
	if h.configSource != nil {
		if _, err := h.configSource.Load(compCtx); err != nil {
			cancelComp()
			return fmt.Errorf("host: load config %s: %w", h.configSource.Name(), err)
		}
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
	addrs := make([]EndpointAddr, 0, len(h.transports))
	for _, t := range h.transports {
		addr, err := t.Bind(compCtx)
		if err != nil {
			return h.failStart(ctx, fmt.Errorf("host: bind %s: %w", t.Name(), err), bound, started, nil, cancelComp)
		}
		bound = append(bound, t)
		addrs = append(addrs, addr)
	}

	serveErrCh := make(chan error, len(h.transports))
	var serveWG sync.WaitGroup
	for _, t := range h.transports {
		serveWG.Add(1)
		go func(tr Transport) {
			defer serveWG.Done()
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
	inst := h.fillEndpoints(addrs)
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

	// Drain RoleEntry while compCtx stays alive, then RoleWorker and RoleAdmin.
	for _, role := range [3]TransportRole{RoleEntry, RoleWorker, RoleAdmin} {
		errs = append(errs, drainByRole(drainCtx, h.transports, role)...)
	}

	// Phase 6: cancel compCtx -> reverse OnStop -> wait Serve goroutines.
	cancelComp()
	errs = append(errs, stopReverse(drainCtx, started)...)
	if err := waitServe(drainCtx, &serveWG); err != nil {
		errs = append(errs, err)
	}
	for {
		select {
		case err := <-serveErrCh:
			errs = append(errs, err)
		default:
			return errors.Join(errs...)
		}
	}
}

func (h *Host) fillEndpoints(addrs []EndpointAddr) spi.ServiceInstance {
	inst := h.instance
	if len(inst.Endpoints) > 0 {
		return inst
	}
	for i, t := range h.transports {
		if t.Role() != RoleEntry {
			continue
		}
		if addrs[i].Protocol != "" {
			inst.Endpoints = append(inst.Endpoints, addrs[i].Protocol+"://"+addrs[i].Addr)
		} else if addrs[i].Addr != "" {
			inst.Endpoints = append(inst.Endpoints, addrs[i].Addr)
		}
	}
	return inst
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
	cancelComp()
	errs = append(errs, stopReverse(rbCtx, started)...)
	if serveWG != nil {
		if err := waitServe(rbCtx, serveWG); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func drainByRole(ctx context.Context, ts []Transport, role TransportRole) []error {
	var errs []error
	for i := len(ts) - 1; i >= 0; i-- {
		if ts[i].Role() == role {
			if err := ts[i].Drain(ctx); err != nil {
				errs = append(errs, fmt.Errorf("host: drain %s: %w", ts[i].Name(), err))
			}
		}
	}
	return errs
}

func stopReverse(ctx context.Context, started []Stopper) []error {
	var errs []error
	for i := len(started) - 1; i >= 0; i-- {
		if err := started[i].OnStop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("host: stop component: %w", err))
		}
	}
	return errs
}

func waitServe(ctx context.Context, wg *sync.WaitGroup) error {
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("host: wait serve: %w", ctx.Err())
	}
}
