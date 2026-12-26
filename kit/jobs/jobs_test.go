package jobs_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/RunningShrimp/ggo/core"
	"github.com/RunningShrimp/ggo/kit/jobs"
)

func newWorker(t *testing.T, conc, size int) *jobs.Worker {
	t.Helper()
	w, err := jobs.NewWorker(jobs.WithConcurrency(conc), jobs.WithQueueSize(size), jobs.WithDrainTimeout(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestNewWorkerValidation(t *testing.T) {
	if _, err := jobs.NewWorker(jobs.WithConcurrency(0), jobs.WithQueueSize(1)); err == nil {
		t.Fatal("want concurrency error")
	}
	if _, err := jobs.NewWorker(jobs.WithConcurrency(1), jobs.WithQueueSize(0)); err == nil {
		t.Fatal("want queue size error")
	}
}

func TestEnqueueWithoutHandlerRejected(t *testing.T) {
	w := newWorker(t, 1, 4)
	if err := w.Enqueue(context.Background(), jobs.Job{Type: "nope"}); err == nil {
		t.Fatal("want unknown-type error")
	}
}

func TestProcessAndBackpressure(t *testing.T) {
	w := newWorker(t, 1, 1)
	var got jobs.Job
	if err := w.Register("mail", func(ctx context.Context, j jobs.Job) error {
		got = j
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// 启动消费前填满队列，背压断言不依赖调度时机。
	if err := w.Enqueue(t.Context(), jobs.Job{Type: "mail", Payload: "hi"}); err != nil {
		t.Fatal(err)
	}
	if err := w.Enqueue(t.Context(), jobs.Job{Type: "mail"}); !errors.Is(err, jobs.ErrQueueFull) {
		t.Fatalf("want ErrQueueFull, got %v", err)
	}
	if err := w.OnStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := w.OnStop(t.Context()); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if got.Type != "mail" || got.Payload != "hi" {
		t.Fatalf("processed wrong job: %+v", got)
	}
	if err := w.Enqueue(t.Context(), jobs.Job{Type: "mail"}); !errors.Is(err, jobs.ErrQueueClosed) {
		t.Fatalf("want ErrQueueClosed, got %v", err)
	}
}

func TestRetryUntilSuccess(t *testing.T) {
	w := newWorker(t, 1, 8)
	var calls atomic.Int32
	release := make(chan struct{})
	if err := w.Register("flaky", func(ctx context.Context, j jobs.Job) error {
		if calls.Add(1) < 3 {
			return errors.New("transient")
		}
		select {
		case <-release:
		default:
			close(release)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.OnStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := w.Enqueue(context.Background(), jobs.Job{Type: "flaky", MaxRetries: 3}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-release:
	case <-time.After(3 * time.Second):
		t.Fatalf("no success after retries, calls=%d", calls.Load())
	}
	if err := w.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestGracefulDrainFinishesInflight(t *testing.T) {
	w := newWorker(t, 1, 8)
	started := make(chan struct{})
	release := make(chan struct{})
	var finished atomic.Bool
	if err := w.Register("slow", func(ctx context.Context, j jobs.Job) error {
		close(started)
		<-release
		finished.Store(true)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.OnStart(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := w.Enqueue(context.Background(), jobs.Job{Type: "slow", Timeout: 5 * time.Second}); err != nil {
		t.Fatal(err)
	}
	<-started
	stopCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	stopErr := make(chan error, 1)
	go func() { stopErr <- w.OnStop(stopCtx) }()
	time.Sleep(50 * time.Millisecond) // 让 OnStop 进入排空等待
	close(release)
	if err := <-stopErr; err != nil {
		t.Fatalf("drain should succeed: %v", err)
	}
	if !finished.Load() {
		t.Fatal("inflight job must finish during drain")
	}
}

func TestModuleShape(t *testing.T) {
	w := newWorker(t, 1, 1)
	var m core.Module = w
	if m.Name() != "jobs.worker" {
		t.Fatal("module contract")
	}
	m.Routes(nil) // 无 HTTP 面，必须可安全空调用
	var s core.Stopper = w
	if s == nil {
		t.Fatal("stopper contract")
	}
	var e jobs.Enqueuer = w
	if e == nil {
		t.Fatal("enqueuer contract")
	}
}

func TestDetachContextSurvivesParentCancel(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	jctx, jcancel := jobs.DetachContext(parent, time.Second)
	defer jcancel()
	cancel()
	if jctx.Err() != nil {
		t.Fatal("detached ctx must not observe parent cancel")
	}
}

// 在启动上下文仍然有效时，验证并发消费与停机排空。
func TestWorkerStopWithLiveLoopsNoRace(t *testing.T) {
	for round := 0; round < 50; round++ {
		w, err := jobs.NewWorker(jobs.WithConcurrency(2), jobs.WithQueueSize(64))
		if err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		if err := w.Register("noop", func(context.Context, jobs.Job) error { return nil }); err != nil {
			t.Fatalf("round %d register: %v", round, err)
		}
		if err := w.OnStart(context.Background()); err != nil { // ctx 存活：循环保持接收
			t.Fatalf("round %d start: %v", round, err)
		}
		for i := 0; i < 4; i++ {
			if err := w.Enqueue(context.Background(), jobs.Job{Type: "noop"}); err != nil {
				t.Fatalf("round %d enqueue: %v", round, err)
			}
		}
		if err := w.OnStop(context.Background()); err != nil {
			t.Fatalf("round %d stop: %v", round, err)
		}
	}
}

// TestOnStopDrainsBufferedJobs 复现 JOBS-1（2026-12-13 用户裁决：修实现）：
// OnStart 后立即入队并 OnStop，缓冲中的任务必须全部被消费——loop 不得因
// closed 标志在快照处提前退出而丢掉已入队任务（注释承诺"存量任务继续被消费"）。
func TestOnStopDrainsBufferedJobs(t *testing.T) {
	for round := 0; round < 20; round++ {
		w := newWorker(t, 2, 8)
		var done atomic.Int32
		if err := w.Register("j", func(context.Context, jobs.Job) error {
			done.Add(1)
			return nil
		}); err != nil {
			t.Fatalf("round %d register: %v", round, err)
		}
		if err := w.OnStart(context.Background()); err != nil {
			t.Fatalf("round %d start: %v", round, err)
		}
		for i := 0; i < 4; i++ {
			if err := w.Enqueue(context.Background(), jobs.Job{Type: "j"}); err != nil {
				t.Fatalf("round %d enqueue: %v", round, err)
			}
		}
		if err := w.OnStop(context.Background()); err != nil {
			t.Fatalf("round %d stop: %v", round, err)
		}
		if got := done.Load(); got != 4 {
			t.Fatalf("round %d: drained %d jobs, want 4", round, got)
		}
		if err := w.Enqueue(context.Background(), jobs.Job{Type: "j"}); !errors.Is(err, jobs.ErrQueueClosed) {
			t.Fatalf("round %d: enqueue after stop = %v, want ErrQueueClosed", round, err)
		}
		if err := w.Register("j2", func(context.Context, jobs.Job) error { return nil }); !errors.Is(err, jobs.ErrQueueClosed) {
			t.Fatalf("round %d: register after stop = %v, want ErrQueueClosed", round, err)
		}
	}
}

// 启动上下文取消后应拒绝新任务，即便所有工作协程都在忙。
func TestCancelDrainsAcceptedJobs(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorker(t, 1, 4)
		release := make(chan struct{})
		var count int
		if err := w.Register("mail", func(context.Context, jobs.Job) error {
			<-release
			count++
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		if err := w.OnStart(ctx); err != nil {
			t.Fatal(err)
		}
		job := jobs.Job{Type: "mail"}
		for range 3 {
			if err := w.Enqueue(t.Context(), job); err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		cancel()
		if err := w.Enqueue(t.Context(), job); !errors.Is(err, jobs.ErrQueueClosed) {
			t.Errorf("enqueue after cancellation = %v, want ErrQueueClosed", err)
		}
		close(release)
		synctest.Wait()
		if count != 3 {
			t.Errorf("drained %d jobs, want 3", count)
		}
		if err := w.OnStop(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestRepeatedStopAfterTimeout(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := newWorker(t, 1, 1)
		release := make(chan struct{})
		if err := w.Register("slow", func(context.Context, jobs.Job) error {
			<-release
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if err := w.OnStart(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := w.Enqueue(t.Context(), jobs.Job{Type: "slow"}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if err := w.OnStop(t.Context()); err == nil {
			t.Error("expected drain timeout")
		}
		close(release)
		for range 2 {
			if err := w.OnStop(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// 启动上下文取消后，空闲工作协程也应及时退出。
func TestLoopCtxCancelStopsLoops(t *testing.T) {
	w := newWorker(t, 2, 4)
	done := make(chan struct{})
	if err := w.Register("fast", func(context.Context, jobs.Job) error { close(done); return nil }); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := w.OnStart(ctx); err != nil {
		t.Fatal(err)
	}
	if err := w.Enqueue(context.Background(), jobs.Job{Type: "fast"}); err != nil {
		t.Fatal(err)
	}
	<-done
	cancel()
	if err := w.OnStop(context.Background()); err != nil {
		t.Fatalf("stop after ctx cancel: %v", err)
	}
	if err := w.Enqueue(context.Background(), jobs.Job{Type: "fast"}); !errors.Is(err, jobs.ErrQueueClosed) {
		t.Fatalf("enqueue after stop = %v, want ErrQueueClosed", err)
	}
}

func TestWorkerRecoversPanicAndContinues(t *testing.T) {
	w := newWorker(t, 1, 4)
	var firstRan, secondRan atomic.Bool
	secondDone := make(chan struct{})
	if err := w.Register("panic", func(context.Context, jobs.Job) error {
		firstRan.Store(true)
		panic("boom")
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.Register("ok", func(context.Context, jobs.Job) error {
		secondRan.Store(true)
		close(secondDone)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.OnStart(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := w.Enqueue(context.Background(), jobs.Job{Type: "panic"}); err != nil {
		t.Fatal(err)
	}
	if err := w.Enqueue(context.Background(), jobs.Job{Type: "ok"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-secondDone:
	case <-time.After(2 * time.Second):
		t.Fatalf("worker did not continue after panic (firstRan=%v secondRan=%v)", firstRan.Load(), secondRan.Load())
	}
	if err := w.OnStop(context.Background()); err != nil {
		t.Fatalf("OnStop after panic failed: %v", err)
	}
	if !firstRan.Load() || !secondRan.Load() {
		t.Fatalf("expected both jobs to run: first=%v second=%v", firstRan.Load(), secondRan.Load())
	}
}
