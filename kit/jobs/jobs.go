// Package jobs 提供内存有界任务队列与工作池模块（docs/design/02 §6）：
// 队列满时返回 ErrQueueFull，停机时停止接收并排空已入队的任务。
package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core"
)

const (
	retryBaseDelay = 10 * time.Millisecond
	retryMaxDelay  = 5 * time.Second
)

// DetachContext 让任务不受请求取消影响、只受自身超时约束。
func DetachContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), timeout)
}

// ErrQueueFull 队列已满（背压信号，调用方应拒绝或降级）。
var ErrQueueFull = errors.New("jobs: queue full")

// ErrQueueClosed 队列已关闭（停机后 Enqueue 必失败）。
var ErrQueueClosed = errors.New("jobs: queue closed")

// Job 是一个待执行任务。
type Job struct {
	// Type 处理器路由键（Register 时声明的名字）。
	Type string
	// Payload 任意负载（内存队列不序列化；持久化实现需自行编码）。
	Payload any
	// IdempotencyKey 透传给处理器，内存队列不做去重。
	IdempotencyKey string
	// Timeout 单次执行超时（缺省 30s）。
	Timeout time.Duration
	// MaxRetries 最大重试次数（不含首跑；缺省 0）。
	MaxRetries int
	// attempt 当前执行次数（内部）。
	attempt int
}

// Handler 处理一类任务。
type Handler func(ctx context.Context, job Job) error

// Enqueuer 是队列的写入侧。
type Enqueuer interface {
	Enqueue(ctx context.Context, job Job) error
}

// WorkerConfig 是 NewWorker 的构造配置。
type WorkerConfig struct {
	// Concurrency 并发工作协程数（>0）。
	Concurrency int
	// QueueSize 有界队列长度（>0）。
	QueueSize int
	// DrainTimeout 停机排空在途任务的最长等待（缺省 10s）。
	DrainTimeout time.Duration
}

// Worker 是有界内存队列 + 工作池，实现 core.Module、core.Starter、
// core.Stopper 与 Enqueuer。注册进 App 后随应用启停。
type Worker struct {
	NameValue string

	cfg       WorkerConfig
	ch        chan Job
	h         map[string]Handler
	mu        sync.RWMutex
	closed    bool
	stopCh    chan struct{}
	canceled  <-chan struct{}
	stopWatch func() bool
	active    int
	done      chan struct{}
}

// WorkerOption 定制 WorkerConfig（V-1 functional options，映射见 docs/api-migration.md）。
type WorkerOption func(*WorkerConfig)

// WithConcurrency 设置并发工作协程数（>0）。
func WithConcurrency(n int) WorkerOption { return func(c *WorkerConfig) { c.Concurrency = n } }

// WithQueueSize 设置有界队列长度（>0）。
func WithQueueSize(n int) WorkerOption { return func(c *WorkerConfig) { c.QueueSize = n } }

// WithDrainTimeout 设置停机排空在途任务的最长等待（缺省 10s）。
func WithDrainTimeout(d time.Duration) WorkerOption {
	return func(c *WorkerConfig) { c.DrainTimeout = d }
}

// NewWorker 以 functional options 构造并校验并发与队列长度。
func NewWorker(opts ...WorkerOption) (*Worker, error) {
	var cfg WorkerConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.Concurrency <= 0 {
		return nil, fmt.Errorf("jobs: Concurrency must be > 0")
	}
	if cfg.QueueSize <= 0 {
		return nil, fmt.Errorf("jobs: QueueSize must be > 0")
	}
	if cfg.DrainTimeout <= 0 {
		cfg.DrainTimeout = 10 * time.Second
	}
	return &Worker{
		NameValue: "jobs.worker",
		cfg:       cfg,
		ch:        make(chan Job, cfg.QueueSize),
		h:         make(map[string]Handler),
		stopCh:    make(chan struct{}),
		done:      make(chan struct{}),
	}, nil
}

// Name 实现 core.Module。
func (w *Worker) Name() string { return w.NameValue }

// Routes 实现 core.Module（无 HTTP 面）。
func (w *Worker) Routes(r *core.Router) {}

// Register 绑定或替换指定类型的处理器，队列关闭后拒绝注册。
func (w *Worker) Register(jobType string, h Handler) error {
	if jobType == "" || h == nil {
		return fmt.Errorf("jobs: type and handler are required")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closing() {
		return ErrQueueClosed
	}
	w.h[jobType] = h
	return nil
}

// Enqueue 入队；满则 ErrQueueFull（背压），关则 ErrQueueClosed。
// 发送在读锁内完成：与 OnStop 的 close（写锁）互斥，杜绝 send-on-closed。
func (w *Worker) Enqueue(ctx context.Context, job Job) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	w.mu.RLock()
	defer w.mu.RUnlock()
	if w.closing() {
		return ErrQueueClosed
	}
	if _, ok := w.h[job.Type]; !ok {
		return fmt.Errorf("jobs: no handler for type %q", job.Type)
	}
	select {
	case w.ch <- job:
		return nil
	default:
		return ErrQueueFull
	}
}

// closing 在持锁时调用。取消信号可先于 AfterFunc 回调到达。
func (w *Worker) closing() bool {
	select {
	case <-w.canceled:
		return true
	default:
		return w.closed
	}
}

// OnStart 启动工作协程。取消 ctx 和 OnStop 均触发排空。
func (w *Worker) OnStart(ctx context.Context) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closing() {
		return ErrQueueClosed
	}
	if w.active != 0 {
		return nil
	}
	w.canceled = ctx.Done()
	w.stopWatch = context.AfterFunc(ctx, w.closeQueue)
	w.active = w.cfg.Concurrency
	for range w.cfg.Concurrency {
		go w.loop(ctx)
	}
	return nil
}

func (w *Worker) loop(ctx context.Context) {
	defer func() {
		w.mu.Lock()
		w.active--
		if w.active == 0 {
			close(w.done)
		}
		w.mu.Unlock()
	}()
	// 关闭只阻止新任务入队，range 会继续消费缓冲中已接收的任务。
	for job := range w.ch {
		w.run(ctx, job)
	}
}

func (w *Worker) run(ctx context.Context, job Job) {
	w.mu.RLock()
	h := w.h[job.Type]
	w.mu.RUnlock()
	if h == nil {
		return
	}
	timeout := job.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	jctx, cancel := DetachContext(ctx, timeout)
	defer cancel()
	defer func() {
		if r := recover(); r != nil {
			slog.ErrorContext(jctx, "jobs: handler panicked",
				slog.String("type", job.Type),
				slog.Any("panic", r),
				slog.String("stack", string(debug.Stack())),
			)
		}
	}()
	if err := h(jctx, job); err != nil && job.attempt < job.MaxRetries {
		w.retry(ctx, job)
	}
}

func (w *Worker) retry(ctx context.Context, job Job) {
	delay := retryBackoff(job.attempt)
	job.attempt++
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-timer.C:
		// 重试仍受队列容量和停机约束，无法入队时放弃。
		_ = w.Enqueue(ctx, job)
	case <-ctx.Done():
	case <-w.stopCh:
	}
}

func retryBackoff(attempt int) time.Duration {
	if attempt <= 0 {
		return retryBaseDelay
	}
	d := retryBaseDelay
	for range attempt {
		if d >= retryMaxDelay/2 {
			return retryMaxDelay
		}
		d *= 2
	}
	return d
}

func (w *Worker) closeQueue() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return
	}
	w.closed = true
	close(w.stopCh)
	close(w.ch)
	if w.stopWatch != nil {
		w.stopWatch()
		w.stopWatch = nil
	}
	if w.active == 0 {
		close(w.done)
	}
}

// OnStop 停止接收并等待排空。超时后可再次调用，所有调用等待同一批工作协程。
func (w *Worker) OnStop(ctx context.Context) error {
	w.closeQueue()
	select {
	case <-w.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("jobs: drain interrupted: %w", ctx.Err())
	case <-time.After(w.cfg.DrainTimeout):
		return fmt.Errorf("jobs: drain exceeded %s", w.cfg.DrainTimeout)
	}
}
