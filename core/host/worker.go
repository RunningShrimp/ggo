package host

import (
	"context"
	"errors"
	"fmt"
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
type WorkerOption func(*WorkerTransport) error

func WithWorkerName(name string) WorkerOption {
	return func(w *WorkerTransport) error { w.name = name; return nil }
}
func WithWorkerRun(fn func(context.Context, <-chan struct{}) error) WorkerOption {
	return func(w *WorkerTransport) error { w.run = fn; return nil }
}
func WithDrainTimeout(d time.Duration) WorkerOption {
	return func(w *WorkerTransport) error { w.timeout = d; return nil }
}
func WithWorkerHealth(fn func(context.Context) error) WorkerOption {
	return func(w *WorkerTransport) error { w.health = fn; return nil }
}
func NewWorkerTransport(opts ...WorkerOption) (*WorkerTransport, error) {
	w := &WorkerTransport{health: noop, timeout: 10 * time.Second, stop: make(chan struct{}), done: make(chan struct{})}
	if err := contract.ApplyOptions(w, opts, "host: nil option"); err != nil {
		return nil, err
	}
	if strings.TrimSpace(w.name) == "" || w.run == nil || w.timeout <= 0 || w.health == nil {
		return nil, errors.New("host: worker requires name, run, positive timeout and non-nil hooks")
	}
	return w, nil
}
func (w *WorkerTransport) Name() string                     { return w.name }
func (w *WorkerTransport) Role() TransportRole              { return RoleWorker }
func (w *WorkerTransport) Health(ctx context.Context) error { return w.health(ctx) }
func (w *WorkerTransport) Bind(context.Context) (EndpointAddr, error) {
	return EndpointAddr{Protocol: "inproc", Addr: w.name}, nil
}
func (w *WorkerTransport) signal() { w.once.Do(func() { close(w.stop) }) }
func (w *WorkerTransport) Serve(ctx context.Context) (err error) {
	if !w.started.CompareAndSwap(false, true) {
		return nil
	}
	defer close(w.done)
	defer context.AfterFunc(ctx, w.signal)()
	defer func() {
		if rec := recover(); rec != nil {
			err = fmt.Errorf("host: worker %s panicked: %v\n%s", w.name, rec, debug.Stack())
		}
	}()
	return w.run(ctx, w.stop)
}
func (w *WorkerTransport) Drain(ctx context.Context) error {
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
