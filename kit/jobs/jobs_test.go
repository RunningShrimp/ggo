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
		select {
		case started <- struct{}{}:
		default:
		}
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

func TestPoolNilContextCancelSkipsQueuedAndPreservesPrincipalTenant(t *testing.T) {
	pool, err := jobs.NewPool(jobs.WithConcurrency(1), jobs.WithQueueSize(4), jobs.WithDrainTimeout(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	//lint:ignore SA1012 intentionally verifying nil context guards
	if err := pool.Serve(nil); err == nil {
		t.Fatal("expected Serve(nil) error")
	}
	//lint:ignore SA1012 intentionally verifying nil context guards
	if err := pool.Drain(nil); err == nil {
		t.Fatal("expected Drain(nil) error")
	}

	// Serve cancellation stops unstarted queued jobs and cancels active job.
	p1, err := jobs.NewPool(jobs.WithConcurrency(1), jobs.WithQueueSize(4), jobs.WithDrainTimeout(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	var queuedRan atomic.Int32
	if err := p1.Register("first", func(ctx context.Context, _ jobs.Job) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if err := p1.Register("second", func(context.Context, jobs.Job) error {
		queuedRan.Add(1)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	if err := p1.Enqueue(ctx, jobs.Job{Type: "first"}); err != nil {
		t.Fatal(err)
	}
	if err := p1.Enqueue(ctx, jobs.Job{Type: "second"}); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- p1.Serve(ctx) }()
	<-started
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("Serve did not exit after cancel")
	}
	if queuedRan.Load() != 0 {
		t.Fatalf("unstarted queued job ran after Serve cancel: %d", queuedRan.Load())
	}

	// Drain timeout also skips unstarted queued jobs.
	p2, err := jobs.NewPool(jobs.WithConcurrency(1), jobs.WithQueueSize(4), jobs.WithDrainTimeout(30*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	started2 := make(chan struct{})
	var queuedRan2 atomic.Int32
	if err := p2.Register("first", func(ctx context.Context, _ jobs.Job) error {
		close(started2)
		<-ctx.Done()
		return ctx.Err()
	}); err != nil {
		t.Fatal(err)
	}
	if err := p2.Register("second", func(context.Context, jobs.Job) error {
		queuedRan2.Add(1)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithCancel(t.Context())
	defer cancel2()
	if err := p2.Enqueue(ctx2, jobs.Job{Type: "first"}); err != nil {
		t.Fatal(err)
	}
	if err := p2.Enqueue(ctx2, jobs.Job{Type: "second"}); err != nil {
		t.Fatal(err)
	}
	done2 := make(chan error, 1)
	go func() { done2 <- p2.Serve(ctx2) }()
	<-started2
	if err := p2.Drain(t.Context()); err == nil {
		t.Fatal("expected Drain timeout error")
	}
	<-done2
	if queuedRan2.Load() != 0 {
		t.Fatalf("unstarted queued job ran after Drain timeout: %d", queuedRan2.Load())
	}

	// Enqueue preserves Principal and Tenant into handler and invoker middleware.
	var metaHasPrincipal bool
	var metaSubj, gotSubj, gotTenant, gotTenantOnly string
	p3, err := jobs.NewPool(
		jobs.WithConcurrency(1),
		jobs.WithQueueSize(4),
		jobs.WithDrainTimeout(time.Second),
		jobs.WithInvokerMiddleware(func(next spi.Invoker) spi.Invoker {
			return func(ctx context.Context, m *spi.CallMeta, in any) (any, error) {
				if m.HasPrincipal {
					metaHasPrincipal = true
					metaSubj = m.Principal.Subject
				}
				return next(ctx, m, in)
			}
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	gotCh := make(chan struct{}, 2)
	if err := p3.Register("auth", func(ctx context.Context, _ jobs.Job) error {
		if p, ok := contract.PrincipalFromContext(ctx); ok {
			gotSubj = p.Subject
		}
		gotTenant = contract.TenantFromContext(ctx)
		gotCh <- struct{}{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := p3.Register("tenant_only", func(ctx context.Context, _ jobs.Job) error {
		gotTenantOnly = contract.TenantFromContext(ctx)
		gotCh <- struct{}{}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	authCtx := contract.ContextWithPrincipal(t.Context(), contract.Principal{Subject: "alice", Tenant: "t-auth"})
	if err := p3.Enqueue(authCtx, jobs.Job{Type: "auth"}); err != nil {
		t.Fatal(err)
	}
	tenantCtx := contract.ContextWithTenant(t.Context(), "t-only")
	if err := p3.Enqueue(tenantCtx, jobs.Job{Type: "tenant_only"}); err != nil {
		t.Fatal(err)
	}
	ctx3, cancel3 := context.WithCancel(t.Context())
	defer cancel3()
	done3 := make(chan error, 1)
	go func() { done3 <- p3.Serve(ctx3) }()
	for range 2 {
		select {
		case <-gotCh:
		case <-time.After(time.Second):
			t.Fatal("timed out waiting for auth/tenant jobs")
		}
	}
	if err := p3.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-done3
	if !metaHasPrincipal || metaSubj != "alice" || gotSubj != "alice" || gotTenant != "t-auth" || gotTenantOnly != "t-only" {
		t.Fatalf(
			"principal/tenant mismatch: meta=%v/%q subj=%q tenant=%q tenantOnly=%q",
			metaHasPrincipal, metaSubj, gotSubj, gotTenant, gotTenantOnly,
		)
	}
}

func TestPoolDuplicateServeDrainRetryAndDroppedCallback(t *testing.T) {
	var attempts atomic.Int32
	var dropped atomic.Int32
	pool, err := jobs.NewPool(
		jobs.WithConcurrency(1),
		jobs.WithQueueSize(4),
		jobs.WithDrainTimeout(time.Second),
		jobs.WithRetryBaseDelay(time.Second),
		jobs.WithOnError(func(j jobs.Job, err error, dead bool) {
			if j.Type == "queued_drop" && dead && errors.Is(err, context.Canceled) {
				dropped.Add(1)
			}
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	if err := pool.Register("retry_on_drain", func(context.Context, jobs.Job) error {
		if attempts.Add(1) == 1 {
			close(started)
			return errors.New("transient")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- pool.Serve(ctx) }()
	if err := pool.Enqueue(ctx, jobs.Job{Type: "retry_on_drain", MaxRetries: 2}); err != nil {
		t.Fatal(err)
	}
	<-started
	// Duplicate Serve returns error.
	if err := pool.Serve(ctx); err == nil {
		t.Fatal("expected duplicate Serve error")
	}
	// Already-accepted job retries and succeeds within Drain budget.
	if err := pool.Drain(t.Context()); err != nil {
		t.Fatalf("Drain failed: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatalf("Serve failed: %v", err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("expected retry during Drain, attempts=%d", attempts.Load())
	}

	// Unread buffered jobs report onError(job, drainCtx.Err(), true) on Drain timeout.
	p2, err := jobs.NewPool(
		jobs.WithConcurrency(1),
		jobs.WithQueueSize(4),
		jobs.WithDrainTimeout(20*time.Millisecond),
		jobs.WithOnError(func(j jobs.Job, err error, dead bool) {
			if j.Type == "queued_drop" && dead && errors.Is(err, context.Canceled) {
				dropped.Add(1)
			}
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	s2 := make(chan struct{})
	_ = p2.Register("hold", func(ctx context.Context, _ jobs.Job) error {
		close(s2)
		<-ctx.Done()
		return ctx.Err()
	})
	_ = p2.Register("queued_drop", func(context.Context, jobs.Job) error { return nil })
	_ = p2.Enqueue(t.Context(), jobs.Job{Type: "hold"})
	_ = p2.Enqueue(t.Context(), jobs.Job{Type: "queued_drop"})
	_ = p2.Enqueue(t.Context(), jobs.Job{Type: "queued_drop"})
	ctx2, cancel2 := context.WithCancel(t.Context())
	defer cancel2()
	done2 := make(chan error, 1)
	go func() { done2 <- p2.Serve(ctx2) }()
	<-s2
	if err := p2.Drain(t.Context()); err == nil {
		t.Fatal("expected Drain timeout")
	}
	<-done2
	if dropped.Load() != 2 {
		t.Fatalf("expected 2 unread buffered jobs reported via onError, got %d", dropped.Load())
	}
}
