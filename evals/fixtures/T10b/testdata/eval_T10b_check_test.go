package main

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ggo-framework/ggo/kit/jobs"
)

func TestEvalT10bStartStopDrain(t *testing.T) {
	var done atomic.Int32
	w := NewCouponSender(func(ctx context.Context, job jobs.Job) error {
		done.Add(1)
		return nil
	})
	ctx := context.Background()

	// 启动前先入队两笔任务。
	for i := 0; i < 2; i++ {
		if err := w.Enqueue(ctx, jobs.Job{Type: "send-coupon"}); err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
	}

	// 启动消费：等两笔全部处理完成再干净停机。
	if err := w.OnStart(ctx); err != nil {
		t.Fatalf("start: %v", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for done.Load() < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if err := w.OnStop(ctx); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if got := done.Load(); got != 2 {
		t.Fatalf("drained %d jobs, want 2", got)
	}
}
