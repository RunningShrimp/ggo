package redislimit

import (
	"context"
	"crypto/rand"
	"errors"
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func TestRedisLockerIntegration(t *testing.T) {
	if os.Getenv("GGO_INTEGRATION") != "1" {
		t.Skip("set GGO_INTEGRATION=1 with GGO_REDIS_ADDR to run real Redis integration test")
	}
	addr := os.Getenv("GGO_REDIS_ADDR")
	if addr == "" {
		addr = "127.0.0.1:56379"
	}
	client := redis.NewClient(&redis.Options{Addr: addr, ContextTimeoutEnabled: true})
	defer func() { _ = client.Close() }()
	ctx := t.Context()
	prefix := "ggo:it:" + rand.Text() + ":"
	tag := "{" + strings.TrimSuffix(prefix, ":") + "}"
	value, seq := tag+":orders", tag+":seq"
	defer func() { _ = client.Del(ctx, value, seq).Err() }()

	const initial = 1 << 53
	if err := client.Set(ctx, seq, int64(initial), 0).Err(); err != nil {
		t.Fatal(err)
	}
	l := lockerFor(t, client, WithLockPrefix(prefix))
	old := hold(t, l, 500*time.Millisecond)
	if got, err := client.Get(ctx, value).Result(); err != nil || !strings.HasSuffix(got, ":9007199254740993") || old.Token() != initial+1 {
		t.Fatalf("lost precision: token=%d value=%q err=%v", old.Token(), got, err)
	}
	if _, ok, err := l.Acquire(ctx, "orders", time.Second); ok || err != nil {
		t.Fatalf("contention: ok=%t err=%v", ok, err)
	}
	if err := old.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(3 * time.Second); ; {
		n, err := client.Exists(ctx, value).Result()
		if err != nil || time.Now().After(deadline) {
			t.Fatalf("expired lock not reclaimed: %v", err)
		}
		if n == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	next := hold(t, l, time.Minute)
	if next.Token() != initial+2 || !errors.Is(old.Release(ctx), ErrLeaseLost) {
		t.Fatal("stale release or non-monotonic token")
	}
	if err := next.Renew(ctx); err != nil {
		t.Fatal(err)
	}
	// Simulate deletion and immediate takeover while next's local TTL is valid.
	if err := client.Del(ctx, value).Err(); err != nil {
		t.Fatal(err)
	}
	auto := lockerFor(t, client, WithLockPrefix(prefix), WithLockWatchdog(true), WithLockRenewInterval(100*time.Millisecond))
	h := hold(t, auto, 500*time.Millisecond)
	if h.Token() != initial+3 || !errors.Is(next.Renew(ctx), ErrLeaseLost) {
		t.Fatal("stale renewal or invalid successor")
	}
	if ttl, err := client.PTTL(ctx, value).Result(); err != nil || ttl <= 0 || ttl > 500*time.Millisecond {
		t.Fatalf("stale renewal changed TTL: %v %v", ttl, err)
	}
	time.Sleep(1100 * time.Millisecond)
	if _, ok, err := l.Acquire(ctx, "orders", time.Second); ok || err != nil {
		t.Fatalf("watchdog lost lease: ok=%t err=%v", ok, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := h.Release(canceled); err != nil {
		t.Fatal(err)
	}
	if err := client.Set(ctx, seq, int64(math.MaxInt64), 0).Err(); err != nil {
		t.Fatal(err)
	}
	if lease, ok, err := l.Acquire(ctx, "orders", time.Minute); lease != nil || ok || err == nil || errors.Is(err, ErrLockNotAcquired) {
		t.Fatalf("counter overflow: %v %v %v", lease, ok, err)
	}
	if n, err := client.Exists(ctx, value).Result(); err != nil || n != 0 {
		t.Fatalf("lock remained after release or counter overflow: %d %v", n, err)
	}
}
