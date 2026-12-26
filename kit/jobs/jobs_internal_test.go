package jobs

import (
	"context"
	"testing"
	"time"
)

// TestLoopRecoversEscapedPanic verifies Worker.loop catches panics escaping
// before run's defer recover is registered (e.g., DetachContext(nil, ...)),
// decrements w.active, and closes w.done so OnStop cannot deadlock.
func TestLoopRecoversEscapedPanic(t *testing.T) {
	w, err := NewWorker(WithConcurrency(1), WithQueueSize(2), WithDrainTimeout(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Register("ok", func(context.Context, Job) error { return nil }); err != nil {
		t.Fatal(err)
	}
	w.active = 1
	w.ch <- Job{Type: "ok"}
	close(w.ch)

	// Passing nil ctx causes DetachContext(nil, ...) to panic before run's defer recover.
	//lint:ignore SA1012 intentionally passing nil ctx to escape run's defer recover
	w.loop(nil)

	w.mu.RLock()
	active := w.active
	w.mu.RUnlock()
	if active != 0 {
		t.Fatalf("active = %d after loop panic, want 0", active)
	}
	select {
	case <-w.done:
	default:
		t.Fatal("w.done was not closed after loop panic")
	}
}
