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
	// ErrQueueFull is returned by Enqueue when the bounded buffer is full.
	ErrQueueFull = errors.New("jobs: queue full")
	// ErrQueueClosed is returned by Enqueue, Register, or Serve after shutdown begins.
	ErrQueueClosed = errors.New("jobs: queue closed")
)

// Job carries the type, payload, tracing IDs, and retry settings for a queued task.
type Job struct {
	Type, TraceID, RequestID string
	Payload                  []byte
	Timeout                  time.Duration
	MaxRetries, attempt      int
	principal                contract.Principal
	hasPrincipal             bool
	tenant                   string
}

// Handler executes a single dequeued Job.
type Handler func(context.Context, Job) error

// PoolOption configures a Pool.
type PoolOption func(*Pool) error

// WithName sets the transport name reported by Pool.
func WithName(v string) PoolOption {
	return contract.CheckedOption(v != "", "jobs: empty name", func(p *Pool) { p.name = v })
}

// WithConcurrency sets the number of worker goroutines.
func WithConcurrency(n int) PoolOption {
	return contract.CheckedOption(n > 0, "jobs: concurrency <= 0", func(p *Pool) { p.concurrency = n })
}

// WithQueueSize sets the bounded buffer capacity for queued jobs.
func WithQueueSize(n int) PoolOption {
	return contract.CheckedOption(n > 0, "jobs: queueSize <= 0", func(p *Pool) { p.queueSize = n })
}

// WithDrainTimeout sets the maximum time Drain waits for active jobs to finish.
func WithDrainTimeout(d time.Duration) PoolOption {
	return contract.CheckedOption(d > 0, "jobs: drainTimeout <= 0", func(p *Pool) { p.drainTimeout = d })
}

// WithRetryBaseDelay sets the initial exponential backoff delay between retries.
func WithRetryBaseDelay(d time.Duration) PoolOption {
	return contract.CheckedOption(d >= 0, "jobs: retryBaseDelay < 0", func(p *Pool) { p.retryBase = d })
}

// WithOnError registers a callback invoked after a job fails; dead is true once
// retries are exhausted or the job cannot be re-enqueued.
func WithOnError(fn func(Job, error, bool)) PoolOption {
	return contract.CheckedOption(true, "", func(p *Pool) { p.onError = fn })
}

// WithTraceExtractor extracts a trace ID from the caller context during Enqueue.
func WithTraceExtractor(fn spi.TraceExtractor) PoolOption {
	return contract.CheckedOption(true, "", func(p *Pool) { p.extractor = fn })
}

// WithInvokerMiddleware attaches SPI middleware wrapped around registered handlers.
func WithInvokerMiddleware(mws ...spi.Middleware) PoolOption {
	mws = slices.Clone(mws)
	ok := !slices.ContainsFunc(mws, func(m spi.Middleware) bool { return m == nil })
	return contract.CheckedOption(ok, "nil invoker middleware", func(p *Pool) { p.invokers = append(p.invokers, mws...) })
}

// Pool is a bounded in-process worker pool implementing host.Transport.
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
	serving                bool
	canceled               <-chan struct{}
	stopWatch              func() bool
	active                 int
	wg                     sync.WaitGroup
	done, stopCh           chan struct{}
	doneOnce               sync.Once
	drainCtx               context.Context
	drainCancel            context.CancelFunc
}

var _ host.Transport = (*Pool)(nil)

// NewPool constructs and validates a bounded worker Pool.
func NewPool(opts ...PoolOption) (*Pool, error) {
	drainCtx, drainCancel := context.WithCancel(context.Background())
	p := &Pool{
		name:         "jobs.pool",
		drainTimeout: 10 * time.Second,
		retryBase:    50 * time.Millisecond,
		handlers:     map[string]Handler{},
		done:         make(chan struct{}),
		stopCh:       make(chan struct{}),
		drainCtx:     drainCtx,
		drainCancel:  drainCancel,
	}
	if err := contract.ApplyOptions(p, opts, "jobs: nil option"); err != nil {
		drainCancel()
		return nil, err
	}
	if p.concurrency <= 0 || p.queueSize <= 0 {
		drainCancel()
		return nil, errors.New("jobs: concurrency and queueSize required")
	}
	p.ch = make(chan Job, p.queueSize)
	return p, nil
}

// Name returns the configured transport name.
func (p *Pool) Name() string { return p.name }

// Role returns host.RoleWorker.
func (p *Pool) Role() host.TransportRole { return host.RoleWorker }

// Bind returns the in-process transport endpoint descriptor.
func (p *Pool) Bind(context.Context) (host.EndpointAddr, error) {
	return host.EndpointAddr{Protocol: "inproc", Addr: p.name}, nil
}

// Register binds h to jobType before shutdown begins.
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
		call := spi.Chain(func(ctx context.Context, _ *spi.CallMeta, in any) (any, error) {
			return nil, handler(ctx, in.(Job))
		}, p.invokers...)
		h = func(ctx context.Context, j Job) error {
			m := &spi.CallMeta{
				Transport: "job",
				Operation: j.Type,
				Metadata:  map[string]string{"x-request-id": j.RequestID, "trace-id": j.TraceID},
			}
			m.Principal, m.HasPrincipal = contract.PrincipalFromContext(ctx)
			_, err := call(ctx, m, j)
			return err
		}
	}
	p.handlers[jobType] = h
	return nil
}

// Enqueue clones job.Payload and captures tracing, principal, and tenant
// metadata from ctx before queuing job for asynchronous execution.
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
	if principal, ok := contract.PrincipalFromContext(ctx); ok {
		job.principal = principal
		job.hasPrincipal = true
	}
	job.tenant = contract.TenantFromContext(ctx)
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

// Serve runs the worker goroutines until Drain completes or ctx is canceled.
// Canceling ctx closes the queue and cancels drainCtx so unstarted queued jobs
// are not pulled.
func (p *Pool) Serve(ctx context.Context) error {
	if ctx == nil {
		return errors.New("jobs: nil context")
	}
	p.mu.Lock()
	if p.serving {
		p.mu.Unlock()
		return errors.New("jobs: already serving")
	}
	if p.closed {
		p.mu.Unlock()
		return ErrQueueClosed
	}
	select {
	case <-ctx.Done():
		p.mu.Unlock()
		p.closeQueue()
		p.drainCancel()
		p.flushDropped(p.drainCtx.Err())
		return nil
	default:
	}
	p.serving, p.canceled, p.active = true, ctx.Done(), p.concurrency
	p.stopWatch = context.AfterFunc(ctx, func() { p.closeQueue(); p.drainCancel() })
	for range p.concurrency {
		p.wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("jobs: worker panic", "panic", r, "stack", string(debug.Stack()))
				}
			}()
			p.loop(ctx)
		})
	}
	p.mu.Unlock()
	<-p.done
	p.wg.Wait()
	p.drainCancel()
	p.flushDropped(p.drainCtx.Err())
	return nil
}

func (p *Pool) markDone() { p.doneOnce.Do(func() { close(p.done) }) }

func (p *Pool) loop(ctx context.Context) {
	defer func() {
		p.mu.Lock()
		p.active--
		if p.active == 0 {
			p.markDone()
		}
		p.mu.Unlock()
	}()
	for job := range p.ch {
		if err := p.drainCtx.Err(); err != nil {
			p.notifyError(job, err, true)
			continue
		}
		func() {
			defer func() {
				if r := recover(); r != nil {
					slog.Error("jobs: worker panic", "type", job.Type, "panic", r, "stack", string(debug.Stack()))
				}
			}()
			p.run(ctx, job)
		}()
	}
}

func (p *Pool) notifyError(job Job, err error, dead bool) {
	if p.onError == nil {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			slog.Error("jobs: onError panic", "type", job.Type, "panic", r)
		}
	}()
	p.onError(job, err, dead)
}

func (p *Pool) flushDropped(err error) {
	if err == nil {
		return
	}
	for {
		select {
		case job, ok := <-p.ch:
			if !ok {
				return
			}
			p.notifyError(job, err, true)
		default:
			return
		}
	}
}

func (p *Pool) run(ctx context.Context, job Job) {
	for {
		if err := p.drainCtx.Err(); err != nil {
			p.notifyError(job, err, true)
			return
		}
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
		jctx, cancel := context.WithTimeout(p.drainCtx, to)
		err := func() (e error) {
			defer func() {
				if r := recover(); r != nil {
					e = fmt.Errorf("jobs: %q panicked: %v", job.Type, r)
				}
			}()
			if job.hasPrincipal {
				jctx = contract.ContextWithPrincipal(jctx, job.principal)
			}
			if job.tenant != "" {
				jctx = contract.ContextWithTenant(jctx, job.tenant)
			}
			jctx = contract.ContextWithRequestID(jctx, job.RequestID)
			jctx = contract.ContextWithTraceID(jctx, job.TraceID)
			return h(jctx, job)
		}()
		cancel()
		if err == nil {
			return
		}
		dead := job.attempt >= job.MaxRetries
		if !dead {
			if d := min(2*time.Second, max(0, p.retryBase)); d > 0 {
				for range min(max(job.attempt, 0), 10) {
					d = min(2*time.Second, d<<1)
				}
				var ctxDone <-chan struct{}
				if ctx != nil {
					ctxDone = ctx.Done()
				}
				timer := time.NewTimer(d)
				select {
				case <-ctxDone:
				case <-p.drainCtx.Done():
				case <-p.stopCh:
				case <-timer.C:
				}
				timer.Stop()
			}
			job.attempt++
			if perr := p.push(job); perr == nil {
				p.notifyError(job, err, false)
				return
			} else if errors.Is(perr, ErrQueueClosed) && p.drainCtx.Err() == nil {
				p.notifyError(job, err, false)
				continue
			}
			dead = true
		}
		p.notifyError(job, err, dead)
		return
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
		p.markDone()
	}
}

// Drain stops accepting new jobs and waits until active work completes, ctx is
// canceled, or drainTimeout expires; on exit it cancels drainCtx so remaining
// queued jobs are skipped.
func (p *Pool) Drain(ctx context.Context) error {
	if ctx == nil {
		return errors.New("jobs: nil context")
	}
	p.closeQueue()
	defer func() {
		p.drainCancel()
		p.flushDropped(p.drainCtx.Err())
	}()
	timer := time.NewTimer(p.drainTimeout)
	defer timer.Stop()
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("jobs: drain interrupted: %w", ctx.Err())
	case <-timer.C:
		return fmt.Errorf("jobs: drain exceeded %s", p.drainTimeout)
	}
}
