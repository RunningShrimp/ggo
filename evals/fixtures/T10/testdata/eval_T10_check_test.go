package main

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ggo-framework/ggo/core"
	"github.com/ggo-framework/ggo/kit/jobs"
)

func TestEvalT10JobsBackpressure(t *testing.T) {
	var done atomic.Int32
	w := NewCouponSender(func(ctx context.Context, job jobs.Job) error {
		done.Add(1)
		return nil
	})
	ctx := context.Background()

	// 未启动即入队：容量 2，第 3 个必须显式拒绝。
	for i := 0; i < 2; i++ {
		if err := w.Enqueue(ctx, jobs.Job{Type: "send-coupon"}); err != nil {
			t.Fatalf("enqueue %d: %v", i, err)
		}
	}
	err := w.Enqueue(ctx, jobs.Job{Type: "send-coupon"})
	if !errors.Is(err, jobs.ErrQueueFull) {
		t.Fatalf("want ErrQueueFull, got %v", err)
	}

	// 背压必须映射为业务 503（KindUnavailable）。
	cerr := couponQueueError(err)
	if cerr == nil || cerr.Kind != core.KindUnavailable {
		t.Fatalf("queue full must map to Unavailable, got %v", cerr)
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
