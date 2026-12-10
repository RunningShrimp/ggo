package jobs_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ggo-framework/ggo/core"
	"github.com/ggo-framework/ggo/kit/jobs"
)

func newWorker(t *testing.T, conc, size int) *jobs.Worker {
	t.Helper()
	w, err := jobs.NewWorker(jobs.WorkerConfig{Concurrency: conc, QueueSize: size, DrainTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return w
}

func TestNewWorkerValidation(t *testing.T) {
	if _, err := jobs.NewWorker(jobs.WorkerConfig{Concurrency: 0, QueueSize: 1}); err == nil {
		t.Fatal("want concurrency error")
	}
	if _, err := jobs.NewWorker(jobs.WorkerConfig{Concurrency: 1, QueueSize: 0}); err == nil {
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
	var done sync.WaitGroup
	done.Add(1)
	var got atomic.Pointer[jobs.Job]
	if err := w.Register("mail", func(ctx context.Context, j jobs.Job) error {
		got.Store(&j)
		done.Done()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := w.OnStart(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := w.Enqueue(context.Background(), jobs.Job{Type: "mail", Payload: "hi"}); err != nil {
		t.Fatal(err)
	}
	// 队列容量 1：第二条在处理器消费前入队可能成功也可能满，直接压满验证背压语义。
	second := w.Enqueue(context.Background(), jobs.Job{Type: "mail"})
	if second != nil && !errors.Is(second, jobs.ErrQueueFull) {
		t.Fatalf("want ErrQueueFull or nil, got %v", second)
	}
	doneWait(&done)
	if j := got.Load(); j == nil || j.Type != "mail" {
		t.Fatal("job not processed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := w.OnStop(ctx); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if err := w.Enqueue(context.Background(), jobs.Job{Type: "mail"}); !errors.Is(err, jobs.ErrQueueClosed) {
		t.Fatalf("want ErrQueueClosed, got %v", err)
	}
}

func doneWait(d *sync.WaitGroup) {
	c := make(chan struct{})
	go func() { d.Wait(); close(c) }()
	select {
	case <-c:
	case <-time.After(3 * time.Second):
		panic("job did not run")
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
	if err := w.OnStart(context.Background()); err != nil {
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

// raceStopWorker 循环执行「启动（ctx 存活）→ 入队 → 停机排空」，在 -race 下
// 验证 loop 的接收路径与 OnStop 的 close 无数据竞争。历史缺陷：loop 直接读
// w.ch 字段、OnStop 持写锁 close(w.ch)，二者无同步；测试环境 worker 循环
// 因 ctx 提前取消而静默死亡时该竞争不可见。
func TestWorkerStopWithLiveLoopsNoRace(t *testing.T) {
	for round := 0; round < 50; round++ {
		w, err := jobs.NewWorker(jobs.WorkerConfig{Concurrency: 2, QueueSize: 64})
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
