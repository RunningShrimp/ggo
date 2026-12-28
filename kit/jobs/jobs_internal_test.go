package jobs

import (
	"context"
	"testing"
	"time"
)

// TestLoopRecoversEscapedPanic verifies Pool.loop catches panics and decrements active.
func TestLoopRecoversEscapedPanic(t *testing.T) {
	p, err := NewPool(WithConcurrency(1), WithQueueSize(2), WithDrainTimeout(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Register("ok", func(context.Context, Job) error { return nil }); err != nil {
		t.Fatal(err)
	}
	p.active = 1
	p.ch <- Job{Type: "ok"}
	close(p.ch)

	//lint:ignore SA1012 intentionally passing nil ctx to verify escaped panic recovery
	p.loop(nil)

	p.mu.RLock()
	active := p.active
	p.mu.RUnlock()
	if active != 0 {
		t.Fatalf("active = %d after loop panic, want 0", active)
	}
	select {
	case <-p.done:
	default:
		t.Fatal("p.done was not closed after loop panic")
	}
}

func TestRetryBackoffWakesOnDrainCtxCancel(t *testing.T) {
	p, err := NewPool(WithConcurrency(1), WithQueueSize(2), WithRetryBaseDelay(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Register("flaky", func(context.Context, Job) error { return context.DeadlineExceeded }); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.run(context.Background(), Job{Type: "flaky", MaxRetries: 2})
	}()
	time.Sleep(25 * time.Millisecond)
	start := time.Now()
	p.drainCancel()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("retry backoff ignored drainCtx cancellation")
	}
	if elapsed := time.Since(start); elapsed >= 500*time.Millisecond {
		t.Fatalf("retry backoff waited %v after drainCtx cancel", elapsed)
	}
}
