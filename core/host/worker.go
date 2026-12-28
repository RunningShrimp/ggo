package host

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
)

// WorkerTransport runs one pull loop. Drain signals it before dependencies stop.
type WorkerTransport struct {
	name       string
	run        func(context.Context, <-chan struct{}) error
	health     func(context.Context) error
	timeout    time.Duration
	stop, done chan struct{}
	once       sync.Once
	started    atomic.Bool
}

// WorkerOption configures a WorkerTransport.
type WorkerOption func(*WorkerTransport) error

// WithWorkerName sets the worker transport name.
func WithWorkerName(name string) WorkerOption {
	return func(w *WorkerTransport) error { w.name = name; return nil }
}

// WithWorkerRun sets the pull loop function invoked by Serve.
func WithWorkerRun(fn func(context.Context, <-chan struct{}) error) WorkerOption {
	return func(w *WorkerTransport) error { w.run = fn; return nil }
}

// WithDrainTimeout sets the maximum time Drain waits for Serve to exit.
func WithDrainTimeout(d time.Duration) WorkerOption {
	return func(w *WorkerTransport) error { w.timeout = d; return nil }
}

// WithWorkerHealth sets the optional readiness hook for the worker.
func WithWorkerHealth(fn func(context.Context) error) WorkerOption {
	return func(w *WorkerTransport) error { w.health = fn; return nil }
}

// NewWorkerTransport constructs a validated WorkerTransport.
func NewWorkerTransport(opts ...WorkerOption) (*WorkerTransport, error) {
	w := &WorkerTransport{health: noop, timeout: 10 * time.Second, stop: make(chan struct{}), done: make(chan struct{})}
	if err := contract.ApplyOptions(w, opts, "host: nil option"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(w.name) == "" {
		return nil, errors.New("host: worker name must be non-empty")
	}
	if w.run == nil {
		return nil, errors.New("host: worker run function must not be nil")
	}
	if w.timeout <= 0 {
		return nil, errors.New("host: worker drain timeout must be positive")
	}
	if w.health == nil {
		return nil, errors.New("host: worker health hook must not be nil")
	}
	return w, nil
}

// Name returns the worker name.
func (w *WorkerTransport) Name() string { return w.name }

// Role returns RoleWorker.
func (w *WorkerTransport) Role() TransportRole { return RoleWorker }

// Health executes the configured worker health probe.
func (w *WorkerTransport) Health(ctx context.Context) error { return w.health(ctx) }

// Bind returns an in-process endpoint descriptor for the worker.
func (w *WorkerTransport) Bind(context.Context) (EndpointAddr, error) {
	return EndpointAddr{Protocol: "inproc", Addr: w.name}, nil
}

func (w *WorkerTransport) signal() { w.once.Do(func() { close(w.stop) }) }

// Serve runs the worker loop until stop is closed or ctx is canceled.
func (w *WorkerTransport) Serve(ctx context.Context) (err error) {
	if ctx == nil {
		return errors.New("host: nil context")
	}
	if !w.started.CompareAndSwap(false, true) {
		return nil
	}
	defer close(w.done)
	defer context.AfterFunc(ctx, w.signal)()
	defer func() {
		if rec := recover(); rec != nil {
			slog.ErrorContext(ctx, "worker panicked", "worker", w.name, "panic", rec, "stack", string(debug.Stack()))
			err = fmt.Errorf("host: worker %s panicked: %v", w.name, rec)
		}
	}()
	return w.run(ctx, w.stop)
}

// Drain signals the worker to stop and waits up to the configured drain timeout.
func (w *WorkerTransport) Drain(ctx context.Context) error {
	if ctx == nil {
		return errors.New("host: nil context")
	}
	w.signal()
	if w.started.CompareAndSwap(false, true) {
		close(w.done)
	} // Bind rollback before Serve.
	select {
	case <-w.done:
		return nil
	default:
	}
	ctx, cancel := context.WithTimeout(ctx, w.timeout)
	defer cancel()
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
