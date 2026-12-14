package main

import (
	"context"
	"errors"
	"testing"

	"github.com/ggo-framework/ggo/core"
	"github.com/ggo-framework/ggo/kit/jobs"
)

func TestEvalT10aBackpressure(t *testing.T) {
	w := NewCouponSender(func(ctx context.Context, job jobs.Job) error { return nil })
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
}
