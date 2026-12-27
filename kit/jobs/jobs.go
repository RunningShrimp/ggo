// Package jobs provides a bounded in-process Pool implementing host.Transport (RoleWorker).
package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
)

var (
	ErrQueueFull   = errors.New("jobs: queue full")
	ErrQueueClosed = errors.New("jobs: queue closed")
)

type Job struct {
	Type, TraceID, RequestID string
	Payload                  []byte
	Timeout                  time.Duration
	MaxRetries, attempt      int
}
type Handler func(context.Context, Job) error
type PoolOption func(*Pool) error

func popt(ok bool, msg string, fn func(*Pool)) PoolOption {
	return func(p *Pool) error {
		if !ok {
			return errors.New(msg)
		}
		fn(p)
		return nil
	}
}
func WithName(v string) PoolOption {
	return popt(v != "", "jobs: empty name", func(p *Pool) { p.name = v })
}
func WithConcurrency(n int) PoolOption {
	return popt(n > 0, "jobs: concurrency <= 0", func(p *Pool) { p.concurrency = n })
}
func WithQueueSize(n int) PoolOption {
	return popt(n > 0, "jobs: queueSize <= 0", func(p *Pool) { p.queueSize = n })
}
func WithDrainTimeout(d time.Duration) PoolOption {
	return popt(d > 0, "jobs: drainTimeout <= 0", func(p *Pool) { p.drainTimeout = d })
}
func WithRetryBaseDelay(d time.Duration) PoolOption {
	return popt(d >= 0, "jobs: retryBaseDelay < 0", func(p *Pool) { p.retryBase = d })
}
func WithOnError(fn func(Job, error, bool)) PoolOption {
	return popt(true, "", func(p *Pool) { p.onError = fn })
}
func WithTraceExtractor(fn spi.TraceExtractor) PoolOption {
	return popt(true, "", func(p *Pool) { p.extractor = fn })
}

func WithInvokerMiddleware(mws ...spi.Middleware) PoolOption {
	return func(c *Pool) error {
		for _, mw := range mws {
			if mw == nil {
				return errors.New("nil invoker middleware")
			}
		}
		c.invokers = append(c.invokers, mws...)
		return nil
	}
}

type Pool struct {
	invokers               []spi.Middleware
	name                   string
	concurrency, queueSize int
	drainTimeout           time.Duration
	retryBase              time.Duration
	onError                func(Job, error, bool)
	extractor              spi.TraceExtractor
	ch                     chan Job
	handlers               map[string]Handler
	mu                     sync.RWMutex
	closed                 bool
	canceled               <-chan struct{}
	stopWatch              func() bool
	active                 int
	done, stopCh           chan struct{}
}

var _ host.Transport = (*Pool)(nil)

func NewPool(opts ...PoolOption) (*Pool, error) {
	p := &Pool{name: "jobs.pool", drainTimeout: 10 * time.Second, retryBase: 50 * time.Millisecond, handlers: map[string]Handler{}, done: make(chan struct{}), stopCh: make(chan struct{})}
	for _, o := range opts {
		if o == nil {
			return nil, errors.New("jobs: nil option")
		}
		if err := o(p); err != nil {
			return nil, err
		}
	}
	if p.concurrency <= 0 || p.queueSize <= 0 {
		return nil, errors.New("jobs: concurrency and queueSize required")
	}
	p.ch = make(chan Job, p.queueSize)
	return p, nil
}
func (p *Pool) Name() string             { return p.name }
func (p *Pool) Role() host.TransportRole { return host.RoleWorker }
func (p *Pool) Bind(context.Context) (host.EndpointAddr, error) {
	return host.EndpointAddr{Protocol: "inproc", Addr: p.name}, nil
}
func (p *Pool) Register(jobType string, h Handler) error {
	if jobType == "" || h == nil {
		return errors.New("jobs: type and handler required")
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrQueueClosed
	}
	if len(p.invokers) > 0 {
		handler := h
		call := spi.Chain(func(ctx context.Context, _ *spi.CallMeta, in any) (any, error) { return nil, handler(ctx, in.(Job)) }, p.invokers...)
		h = func(ctx context.Context, j Job) error {
			m := &spi.CallMeta{Transport: "job", Operation: j.Type, Metadata: map[string]string{"x-request-id": j.RequestID, "trace-id": j.TraceID}}
			m.Principal, m.HasPrincipal = contract.PrincipalFromContext(ctx)
			_, err := call(ctx, m, j)
			return err
		}
	}
	p.handlers[jobType] = h
	return nil
}
func (p *Pool) Enqueue(ctx context.Context, job Job) error {
	if ctx == nil {
		return errors.New("jobs: nil context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if job.TraceID == "" {
		if p.extractor != nil {
			job.TraceID, _ = p.extractor(ctx)
		} else {
			job.TraceID = contract.TraceIDFromContext(ctx)
		}
	}
	if job.RequestID == "" {
		job.RequestID = contract.RequestIDFromContext(ctx)
	}
	job.Payload = slices.Clone(job.Payload)
	return p.push(job)
}
func (p *Pool) push(job Job) error {
	p.mu.RLock()
	defer p.mu.RUnlock()
	select {
	case <-p.canceled:
		return ErrQueueClosed
	default:
	}
	if p.closed {
		return ErrQueueClosed
	}
	if _, ok := p.handlers[job.Type]; !ok {
		return fmt.Errorf("jobs: no handler for %q", job.Type)
	}
	select {
	case p.ch <- job:
		return nil
	default:
		return ErrQueueFull
	}
}
func (p *Pool) Serve(ctx context.Context) error {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return ErrQueueClosed
	}
	if p.active == 0 {
		p.canceled, p.stopWatch, p.active = ctx.Done(), context.AfterFunc(ctx, p.closeQueue), p.concurrency
		for range p.concurrency {
			go p.loop(ctx)
		}
	}
	p.mu.Unlock()
	<-p.done
	return nil
}
func (p *Pool) loop(ctx context.Context) {
	defer func() {
		p.mu.Lock()
		if p.active--; p.active == 0 {
			close(p.done)
		}
		p.mu.Unlock()
	}()
	defer func() {
		if r := recover(); r != nil {
			slog.Error("jobs: worker panic", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	for job := range p.ch {
		p.run(ctx, job)
	}
}
func (p *Pool) run(ctx context.Context, job Job) {
	p.mu.RLock()
	h := p.handlers[job.Type]
	p.mu.RUnlock()
	if h == nil {
		return
	}
	to := job.Timeout
	if to <= 0 {
		to = 30 * time.Second
	}
	jctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), to)
	defer cancel()
	err := func() (e error) {
		defer func() {
			if r := recover(); r != nil {
				e = fmt.Errorf("jobs: %q panicked: %v", job.Type, r)
			}
		}()
		jctx = contract.ContextWithRequestID(jctx, job.RequestID)
		jctx = contract.ContextWithTraceID(jctx, job.TraceID)
		return h(jctx, job)
	}()
	if err == nil {
		return
	}
	dead := job.attempt >= job.MaxRetries
	if !dead {
		if d := min(2*time.Second, p.retryBase<<min(job.attempt, 10)); d > 0 {
			t := time.NewTimer(d)
			select {
			case <-ctx.Done():
				t.Stop()
			case <-p.stopCh:
				t.Stop()
			case <-t.C:
			}
		}
		job.attempt++
		dead = p.push(job) != nil
	}
	if p.onError != nil {
		p.onError(job, err, dead)
	}
}
func (p *Pool) closeQueue() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	close(p.stopCh)
	close(p.ch)
	if p.stopWatch != nil {
		p.stopWatch()
		p.stopWatch = nil
	}
	if p.active == 0 {
		close(p.done)
	}
}
func (p *Pool) Drain(ctx context.Context) error {
	p.closeQueue()
	t := time.NewTimer(p.drainTimeout)
	defer t.Stop()
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("jobs: drain interrupted: %w", ctx.Err())
	case <-t.C:
		return fmt.Errorf("jobs: drain exceeded %s", p.drainTimeout)
	}
}
