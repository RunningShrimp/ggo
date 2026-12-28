package jobs_test

import (
	"bytes"
	"context"
	"errors"
	"math"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/jobs"
)

func TestPoolTransportTraceCopyPanicAndRetry(t *testing.T) {
	var deadCalls atomic.Int32
	pool, err := jobs.NewPool(
		jobs.WithConcurrency(2),
		jobs.WithQueueSize(8),
		jobs.WithDrainTimeout(2*time.Second),
		jobs.WithRetryBaseDelay(5*time.Millisecond),
		jobs.WithTraceExtractor(func(context.Context) (string, string) {
			return "trace-from-ctx", "span-ignored"
		}),
		jobs.WithOnError(func(_ jobs.Job, _ error, dead bool) {
			if dead {
				deadCalls.Add(1)
			}
		}),
	)
	if err != nil {
		t.Fatalf("NewPool failed: %v", err)
	}
	var _ host.Transport = pool
	if pool.Role() != host.RoleWorker {
		t.Fatalf("Role() = %v, want RoleWorker", pool.Role())
	}

	gotTrace := make(chan string, 1)
	gotPayload := make(chan []byte, 1)
	if err := pool.Register("echo", func(ctx context.Context, j jobs.Job) error {
		if ctx.Err() != nil {
			t.Errorf("job ctx should be detached from request cancel: %v", ctx.Err())
		}
		gotTrace <- j.TraceID
		gotPayload <- j.Payload
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	if err := pool.Register("panic_then_fail", func(context.Context, jobs.Job) error {
		if attempts.Add(1) == 1 {
			panic("boom")
		}
		return errors.New("still failing")
	}); err != nil {
		t.Fatal(err)
	}

	if _, err := pool.Bind(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	serveErr := make(chan error, 1)
	go func() { serveErr <- pool.Serve(ctx) }()

	payload := []byte("hello")
	if err := pool.Enqueue(context.Background(), jobs.Job{Type: "echo", Payload: payload}); err != nil {
		t.Fatal(err)
	}
	payload[0] = 'X' // mutate caller slice after enqueue; job must hold cloned bytes.

	if tr := <-gotTrace; tr != "trace-from-ctx" {
		t.Fatalf("TraceID = %q, want trace-from-ctx", tr)
	}
	if p := <-gotPayload; !bytes.Equal(p, []byte("hello")) {
		t.Fatalf("Payload = %q, want hello", p)
	}

	if err := pool.Enqueue(context.Background(), jobs.Job{Type: "panic_then_fail", MaxRetries: 1}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && deadCalls.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	if deadCalls.Load() != 1 || attempts.Load() != 2 {
		t.Fatalf("deadCalls=%d attempts=%d, want 1/2", deadCalls.Load(), attempts.Load())
	}

	cancel()
	if err := pool.Drain(context.Background()); err != nil {
		t.Fatalf("Drain failed: %v", err)
	}
	if err := <-serveErr; err != nil {
		t.Fatalf("Serve error: %v", err)
	}
}

func TestPoolDrainWakesRetryBackoffPromptly(t *testing.T) {
	started := make(chan struct{}, 1)
	pool, err := jobs.NewPool(
		jobs.WithConcurrency(1),
		jobs.WithQueueSize(4),
		jobs.WithRetryBaseDelay(2*time.Second),
		jobs.WithDrainTimeout(time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Register("flaky", func(context.Context, jobs.Job) error {
		started <- struct{}{}
		return errors.New("retry me")
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = pool.Serve(ctx) }()
	if err := pool.Enqueue(ctx, jobs.Job{Type: "flaky", MaxRetries: 3}); err != nil {
		t.Fatal(err)
	}
	<-started
	time.Sleep(30 * time.Millisecond) // ensure worker is sleeping in retry backoff
	start := time.Now()
	if err := pool.Drain(context.Background()); err != nil {
		t.Fatalf("Drain failed: %v", err)
	}
	if elapsed := time.Since(start); elapsed >= 500*time.Millisecond {
		t.Fatalf("Drain blocked in retry backoff for %v", elapsed)
	}
}

func TestSPIMiddlewareCrossTransportParity(t *testing.T) {
	if _, err := jobs.NewPool(jobs.WithQueueSize(1), jobs.WithConcurrency(1), jobs.WithInvokerMiddleware(nil)); err == nil {
		t.Fatal("nil middleware accepted")
	}
	stop := errors.New("stop")
	var order string
	got := make(chan error, 1)
	pool, err := jobs.NewPool(jobs.WithConcurrency(1), jobs.WithQueueSize(1), jobs.WithOnError(func(_ jobs.Job, err error, _ bool) { got <- err }), jobs.WithInvokerMiddleware(func(next spi.Invoker) spi.Invoker {
		return func(ctx context.Context, m *spi.CallMeta, in any) (any, error) {
			if m.Transport != "job" || m.Operation != "events" || contract.TraceIDFromContext(ctx) != "trace" || contract.RequestIDFromContext(ctx) != "rid" {
				t.Errorf("meta %+v", m)
			}
			order += "a"
			defer func() { order += "z" }()
			return next(ctx, m, in)
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	if err = pool.Register("events", func(_ context.Context, j jobs.Job) error { order += string(j.Payload); return stop }); err != nil {
		t.Fatal(err)
	}
	if err = pool.Enqueue(t.Context(), jobs.Job{Type: "events", Payload: []byte("42"), TraceID: "trace", RequestID: "rid"}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- pool.Serve(ctx) }()
	select {
	case err = <-got:
		if !errors.Is(err, stop) || order != "a42z" {
			t.Fatalf("%s %v", order, err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err = pool.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	if err = <-done; err != nil {
		t.Fatal(err)
	}
}

func TestPoolOnErrorPanicRetryOverflowAndDrainCancel(t *testing.T) {
	ran := make(chan int, 2)
	pool, err := jobs.NewPool(
		jobs.WithConcurrency(1),
		jobs.WithQueueSize(4),
		jobs.WithDrainTimeout(50*time.Millisecond),
		jobs.WithRetryBaseDelay(math.MaxInt64/2),
		jobs.WithOnError(func(j jobs.Job, _ error, _ bool) {
			if j.Type == "fail" {
				panic("onError boom")
			}
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Register("fail", func(context.Context, jobs.Job) error { return errors.New("boom") }); err != nil {
		t.Fatal(err)
	}
	if err := pool.Register("after", func(context.Context, jobs.Job) error { ran <- 1; return nil }); err != nil {
		t.Fatal(err)
	}
	blockedCanceled := make(chan error, 1)
	started := make(chan struct{}, 1)
	if err := pool.Register("block", func(ctx context.Context, _ jobs.Job) error {
		started <- struct{}{}
		<-ctx.Done()
		blockedCanceled <- ctx.Err()
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	serveDone := make(chan error, 1)
	go func() { serveDone <- pool.Serve(ctx) }()

	if err := pool.Enqueue(ctx, jobs.Job{Type: "fail", MaxRetries: 0}); err != nil {
		t.Fatal(err)
	}
	if err := pool.Enqueue(ctx, jobs.Job{Type: "after"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ran:
	case <-time.After(time.Second):
		t.Fatal("worker died after onError panic")
	}

	// Retry delay overflow guard: retryBase=MaxInt64/2 with MaxRetries=1 caps at 2s and wakes on Drain.
	if err := pool.Enqueue(ctx, jobs.Job{Type: "block", Timeout: 5 * time.Second}); err != nil {
		t.Fatal(err)
	}
	<-started
	if err := pool.Drain(t.Context()); err == nil {
		t.Fatal("expected drain timeout error")
	}
	// Second Drain must not double-close done.
	_ = pool.Drain(t.Context())
	select {
	case err := <-blockedCanceled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("blocked job err = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Drain timeout did not cancel running job ctx")
	}
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("Serve err = %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Serve did not exit after drain")
	}
}
