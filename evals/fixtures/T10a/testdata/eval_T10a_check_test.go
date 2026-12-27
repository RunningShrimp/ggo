package main

import (
	"context"
	"errors"
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/kit/jobs"
)

func TestEvalT10aBackpressure(t *testing.T) {
	w := NewCouponSender(func(ctx context.Context, job jobs.Job) error { return nil })
	ctx := context.Background()

	// 未启动即入队：容量 2，第 3 个必须显式拒绝。
	for i := range 2 {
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
	if cerr == nil || cerr.Kind() != contract.KindUnavailable || cerr.Code() != "COUPON_QUEUE_FULL" {
		t.Fatalf("queue full must map to Unavailable/COUPON_QUEUE_FULL, got %v", cerr)
	}
}
