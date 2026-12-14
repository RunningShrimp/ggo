// Package jobs 提供内存有界任务队列与工作池模块（docs/design/02 §6）：
// 背压用 ErrQueueFull 显式拒绝、优雅停机先排空在途任务、ctx 携带 attempt。
package jobs

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RunningShrimp/ggo/core"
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
	// IdempotencyKey 幂等键，同键任务在队列内去重。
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

	cfg    WorkerConfig
	ch     chan Job
	h      map[string]Handler
	mu     sync.RWMutex
	closed atomic.Bool
	wg     sync.WaitGroup // loop 协程：归零 ⟺ 在途任务全部执行完且缓冲排空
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
	}, nil
}

// Name 实现 core.Module。
func (w *Worker) Name() string { return w.NameValue }

// Routes 实现 core.Module（无 HTTP 面）。
func (w *Worker) Routes(r *core.Router) {}

// Register 绑定 Type→Handler（启动后注册返回错误，防运行期竞态）。
func (w *Worker) Register(jobType string, h Handler) error {
	if jobType == "" || h == nil {
		return fmt.Errorf("jobs: type and handler are required")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed.Load() {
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
	if w.closed.Load() {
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

// OnStart 启动工作协程。
func (w *Worker) OnStart(ctx context.Context) error {
	for i := 0; i < w.cfg.Concurrency; i++ {
		w.wg.Add(1)
		go w.loop(ctx)
	}
	return nil
}

func (w *Worker) loop(ctx context.Context) {
	defer w.wg.Done()
	for {
		// 在读锁内快照 channel：与 OnStop 的 close（写锁）互斥，消除字段读写竞争。
		// 快照后对已关闭 channel 的接收先排空剩余缓冲任务、再得到 !ok——closed
		// 标志不能让 loop 提前退出，否则 OnStop 落地时已入队的任务会被丢弃
		// （JOBS-1，2026-12-13 裁决：修实现对齐注释"存量任务继续被消费"）。
		// loop 只经由 ctx 取消或 channel 关闭退出。
		w.mu.RLock()
		ch := w.ch
		w.mu.RUnlock()
		select {
		case <-ctx.Done():
			return
		case job, ok := <-ch:
			if !ok {
				return
			}
			w.run(ctx, job)
		}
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
	if err := h(jctx, job); err != nil && job.attempt < job.MaxRetries {
		// 重试：重新入队（读锁内校验未关闭；满/关即放弃）。
		next := job
		next.attempt++
		w.mu.RLock()
		if !w.closed.Load() {
			select {
			case w.ch <- next:
			default:
			}
		}
		w.mu.RUnlock()
	}
}

// OnStop 停机：关队列 → 等待排空（DrainTimeout）→ 结束工作协程。
func (w *Worker) OnStop(ctx context.Context) error {
	w.mu.Lock()
	w.closed.Store(true)
	close(w.ch) // 不再接收新任务；存量任务继续被消费
	w.mu.Unlock()

	done := make(chan struct{})
	go func() {
		// 只等 loop 协程退出：loop 在关闭后的 channel 上先排空缓冲才收到 !ok，
		// 因此 wg 归零即「在途任务执行完 + 缓冲清空」。不用独立的 inflight
		// WaitGroup——它在排空窗口会被 Add-after-Wait 滥用（-race 报数据竞争）。
		w.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("jobs: drain interrupted: %w", ctx.Err())
	case <-time.After(w.cfg.DrainTimeout):
		return fmt.Errorf("jobs: drain exceeded %s", w.cfg.DrainTimeout)
	}
}
