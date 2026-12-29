package redislimit

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestRedisIntegration(t *testing.T) {
	if os.Getenv("GGO_INTEGRATION") != "1" {
		t.Skip("set GGO_INTEGRATION=1 with GGO_REDIS_ADDR to run real Redis integration test")
	}
	addr := os.Getenv("GGO_REDIS_ADDR")
	if addr == "" {
		addr = "127.0.0.1:56379"
	}

	ctx := context.Background()
	lim, err := New(WithAddr(addr), WithPrefix("ggo:it:"), WithRate(2), WithBurst(2))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := lim.OnStart(ctx); err != nil {
		t.Fatalf("OnStart: %v", err)
	}
	defer func() { _ = lim.OnStop(ctx) }()

	if lim.Client() == nil || lim.Client().Ping(ctx).Err() != nil {
		t.Fatal("native Redis client unavailable")
	}
	if err := lim.Health(ctx); err != nil {
		t.Fatalf("Health: %v", err)
	}

	key := "rl-" + time.Now().Format("150405.000000")
	// Burst=2 allows first 2 immediately, rejects 3rd with positive retryAfter.
	ok1, _, err := lim.Allow(ctx, key)
	if err != nil || !ok1 {
		t.Fatalf("call 1: ok=%v err=%v", ok1, err)
	}
	ok2, _, err := lim.Allow(ctx, key)
	if err != nil || !ok2 {
		t.Fatalf("call 2: ok=%v err=%v", ok2, err)
	}
	ok3, retry, err := lim.Allow(ctx, key)
	if err != nil || ok3 || retry <= 0 {
		t.Fatalf("call 3 expected rate limited with retryAfter>0, got ok=%v retry=%v err=%v", ok3, retry, err)
	}
}
