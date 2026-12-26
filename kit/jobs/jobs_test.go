package jobs_test

import (
	"bytes"
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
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
