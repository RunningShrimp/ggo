package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/kit/jobs"
)

func TestEvalT10bStartStopDrain(t *testing.T) {
	var done atomic.Int32
	w := NewCouponSender(func(ctx context.Context, job jobs.Job) error {
		done.Add(1)
		return nil
	})
	ctx := context.Background()

	// 启动前先入队两笔任务。
	for i := range 2 {
		if err := w.Enqueue(ctx, jobs.Job{Type: "send-coupon"}); err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
	}

	// 启动消费：等待两笔全部处理完成后取消并 Drain，确认无丢无重。
	serveCtx, cancel := context.WithCancel(ctx)
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- w.Serve(serveCtx)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for done.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := w.Drain(ctx); err != nil {
		t.Fatalf("drain: %v", err)
	}
	select {
	case err := <-serveDone:
		if err != nil {
			t.Fatalf("serve: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Serve did not exit after cancel and Drain")
	}
	if got := done.Load(); got != 2 {
		t.Fatalf("drained %d jobs, want 2", got)
	}
}
