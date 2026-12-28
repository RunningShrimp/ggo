package redislimit

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/redis/go-redis/v9"
)

type fakeRedis struct {
	evalFn func(ctx context.Context, script string, keys []string, args ...any) (any, error)
	pingFn func(ctx context.Context) error
	setNX  func(ctx context.Context, key string, val any, ttl time.Duration) (bool, error)
	closed bool
}

func (f *fakeRedis) Ping(ctx context.Context) error {
	if f.pingFn != nil {
		return f.pingFn(ctx)
	}
	return nil
}
func (f *fakeRedis) Close() error { f.closed = true; return nil }
func (f *fakeRedis) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	return f.evalFn(ctx, script, keys, args...)
}
func (f *fakeRedis) SetNX(ctx context.Context, key string, val any, ttl time.Duration) (bool, error) {
	return f.setNX(ctx, key, val, ttl)
}

func TestInterfaceCompliance(t *testing.T) {
	var _ spi.Limiter = (*Limiter)(nil)
	var _ host.Component = (*Limiter)(nil)
	var _ host.Starter = (*Limiter)(nil)
	var _ host.Stopper = (*Limiter)(nil)
	var _ host.HealthChecker = (*Limiter)(nil)
}

func TestNewRejectsNilOptionAndInvalidRate(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("expected error for nil option")
	}
	if _, err := New(WithRate(0), withClient(&fakeRedis{})); err == nil {
		t.Fatal("expected error for non-positive rate")
	}
	if _, err := New(WithBurst(0), withClient(&fakeRedis{})); err == nil {
		t.Fatal("expected error for non-positive burst")
	}
}

func TestAllowFailClosedDefaultAndFailOpenExplicit(t *testing.T) {
	down := errors.New("redis unavailable")
	fr := &fakeRedis{
		evalFn: func(context.Context, string, []string, ...any) (any, error) {
			return nil, down
		},
	}

	// Default MUST be fail-closed (failOpen == false).
	closedLim, err := New(WithRate(10), WithBurst(5), withClient(fr))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	allowed, _, err := closedLim.Allow(context.Background(), "tenant:1")
	if allowed || !errors.Is(err, down) {
		t.Fatalf("expected fail-closed (false, down), got (%v, %v)", allowed, err)
	}

	// Explicit fail-open allows request while still surfacing err.
	openLim, err := New(WithRate(10), WithBurst(5), WithFailOpen(true), withClient(fr))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	allowed, _, err = openLim.Allow(context.Background(), "tenant:1")
	if !allowed || !errors.Is(err, down) {
		t.Fatalf("expected fail-open (true, down), got (%v, %v)", allowed, err)
	}
}

func TestAllowParsesGCRAResponse(t *testing.T) {
	calls := 0
	fr := &fakeRedis{
		evalFn: func(_ context.Context, script string, keys []string, args ...any) (any, error) {
			calls++
			if keys[0] != "rl:user-1" {
				t.Fatalf("unexpected key: %s", keys[0])
			}
			if calls == 1 {
				return []any{int64(1), int64(0)}, nil
			}
			return []any{int64(0), int64(250_000)}, nil
		},
	}
	lim, err := New(WithPrefix("rl:"), WithRate(2), WithBurst(1), withClient(fr))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ok, retry, err := lim.Allow(context.Background(), "user-1")
	if err != nil || !ok || retry != 0 {
		t.Fatalf("call 1: got (%v, %v, %v)", ok, retry, err)
	}
	ok, retry, err = lim.Allow(context.Background(), "user-1")
	if err != nil || ok || retry != 250*time.Millisecond {
		t.Fatalf("call 2: got (%v, %v, %v)", ok, retry, err)
	}
}

func TestTryLockAndOwnerCheckedUnlock(t *testing.T) {
	store := map[string]string{}
	fr := &fakeRedis{
		setNX: func(_ context.Context, key string, val any, _ time.Duration) (bool, error) {
			if _, exists := store[key]; exists {
				return false, nil
			}
			store[key] = val.(string)
			return true, nil
		},
		evalFn: func(_ context.Context, _ string, keys []string, args ...any) (any, error) {
			if store[keys[0]] == args[0].(string) {
				delete(store, keys[0])
				return int64(1), nil
			}
			return int64(0), nil
		},
	}

	lim, err := New(WithPrefix("lock:"), withClient(fr))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	lock1, ok, err := lim.TryLock(context.Background(), "order:1", time.Second)
	if err != nil || !ok {
		t.Fatalf("TryLock 1 failed: %v %v", ok, err)
	}
	if _, ok2, err := lim.TryLock(context.Background(), "order:1", time.Second); err != nil || ok2 {
		t.Fatalf("expected second TryLock contended, got %v %v", ok2, err)
	}

	// Simulate expiry + re-acquisition by caller 2: caller 1 Unlock must NOT delete caller 2's lock.
	store["lock:order:1"] = "caller-2-token"
	if err := lock1.Unlock(context.Background()); err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	if store["lock:order:1"] != "caller-2-token" {
		t.Fatal("stale lock owner deleted another caller's lock")
	}
}

func TestGCRALuaFormatsIntegerMicros(t *testing.T) {
	if !strings.Contains(gcraLua, "string.format('%.0f', new_tat)") {
		t.Fatalf("expected gcraLua to avoid tostring scientific truncation, got:\n%s", gcraLua)
	}
	if strings.Contains(gcraLua, "tostring(new_tat)") {
		t.Fatalf("gcraLua must not use tostring(new_tat)")
	}
}

func TestLimiterWithName(t *testing.T) {
	l, err := New(WithName("custom-redis"), WithAddr("127.0.0.1:6379"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if l.Name() != "custom-redis" {
		t.Fatalf("Name() = %q, want custom-redis", l.Name())
	}
}

func TestLimiterNativeClient(t *testing.T) {
	for _, opt := range []Option{WithAddr("localhost:6379"), withClient(&fakeRedis{})} {
		l, err := New(opt)
		if err != nil {
			t.Fatal(err)
		}
		if l.Client() != nil {
			t.Fatal("uninitialized or mock client escaped")
		}
	}
	var missing *redis.Client
	if _, err := New(WithClient(missing)); err == nil {
		t.Fatal("typed nil client accepted")
	}
	c := redis.NewClient(&redis.Options{Addr: "localhost:6379"})
	l, err := New(WithClient(c))
	if err != nil {
		t.Fatal(err)
	}
	if l.Client() != c {
		t.Fatal("native client not returned")
	}
	if err = l.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if l.Client() != nil {
		t.Fatal("closed client exposed")
	}
}

func TestNewRejectsEmissionAndBurstOverflow(t *testing.T) {
	if _, err := New(WithRate(1e-20), WithBurst(1), withClient(&fakeRedis{})); err == nil {
		t.Fatal("expected error for extreme low rate overflowing int64")
	}
	if _, err := New(WithRate(1), WithBurst(math.MaxInt), withClient(&fakeRedis{})); err == nil {
		t.Fatal("expected error for huge burst overflowing int64")
	}
}
