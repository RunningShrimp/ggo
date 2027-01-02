package redislimit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/redis/go-redis/v9"
)

// Unit tests control time, lost replies and ownership changes. The Podman test
// runs the same contract against Redis's actual Lua implementation.
type lockClient struct {
	redis.UniversalClient
	mu              sync.Mutex
	key, value      string
	seqKey          string
	expires         time.Time
	seq             uint64
	renews, deletes int
	err             error
	beforeReply     func(context.Context, string)
}

func (c *lockClient) Eval(ctx context.Context, script string, keys []string, args ...any) *redis.Cmd {
	if c.beforeReply != nil {
		defer c.beforeReply(ctx, script)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	reply := redis.NewCmdResult
	if ctx.Err() != nil {
		return reply(nil, ctx.Err())
	}
	if !time.Now().Before(c.expires) {
		c.value = ""
	}
	if len(keys) == 2 {
		if c.err != nil {
			return reply(nil, c.err)
		}
		tagEnd := strings.IndexByte(keys[0], '}')
		if tagEnd <= 1 || keys[0][0] != '{' || keys[1] != keys[0][:tagEnd+1]+":seq" || !strings.Contains(script, "INCR") {
			return reply(nil, errors.New("missing same-slot counter"))
		}
		if c.value != "" {
			return reply([]any{int64(0), int64(0)}, nil)
		}
		c.seq++
		token := strconv.FormatUint(c.seq, 10)
		c.key, c.seqKey, c.value = keys[0], keys[1], args[1].(string)+":"+token
		c.expires = time.Now().Add(time.Duration(args[0].(int64)) * time.Millisecond)
		return reply([]any{int64(1), token}, nil)
	}
	if keys[0] != c.key || args[0] != c.value {
		return reply(int64(0), nil)
	}
	switch {
	case strings.Contains(script, "PEXPIRE"):
		c.renews++
		if c.err != nil {
			return reply(nil, c.err)
		}
		c.expires = time.Now().Add(time.Duration(args[1].(int64)) * time.Millisecond)
	case strings.Contains(script, "DEL"):
		c.deletes++
		if c.err != nil {
			return reply(nil, c.err)
		}
		if _, ok := ctx.Deadline(); !ok {
			return reply(nil, errors.New("unbounded cleanup"))
		}
		c.value = ""
	default:
		return reply(nil, errors.New("unexpected script"))
	}
	return reply(int64(1), nil)
}

func lockerFor(t *testing.T, c redis.UniversalClient, opts ...LockerOption) spi.Locker {
	t.Helper()
	l, err := NewLocker(append([]LockerOption{WithLockClient(c)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func hold(t *testing.T, l spi.Locker, ttl time.Duration) LeaseHandle {
	t.Helper()
	lease, ok, err := l.Acquire(t.Context(), "orders", ttl)
	if !ok || err != nil || lease == nil || lease.Token() == 0 || lease.Lost() == nil {
		t.Fatalf("Acquire: %v %t %v", lease, ok, err)
	}
	return lease
}

func TestRedisLocker_FencingTokenMonotonic(t *testing.T) {
	c := &lockClient{seq: 1 << 53}
	l := lockerFor(t, c)
	for i := uint64(1); i <= 3; i++ {
		h := hold(t, l, time.Minute)
		want := uint64(1<<53) + i
		if h.Token() != want || c.key != "{ggo:lock}:orders" || c.seqKey != "{ggo:lock}:seq" ||
			!strings.HasSuffix(c.value, fmt.Sprintf(":%d", want)) {
			t.Fatalf("lease %d, key=%q seq=%q val=%q", h.Token(), c.key, c.seqKey, c.value)
		}
		if b, ok, err := l.Acquire(t.Context(), "orders", time.Second); b != nil || ok || err != nil {
			t.Fatalf("contention: %v %t %v", b, ok, err)
		}
		if err := h.Renew(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := h.Release(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	// A distinct lock key shares the exact same single sequence key.
	other, ok, err := l.Acquire(t.Context(), "payments", time.Minute)
	if !ok || err != nil || other.Token() != uint64(1<<53)+4 || c.seqKey != "{ggo:lock}:seq" || c.key != "{ggo:lock}:payments" {
		t.Fatalf("shared seq mismatch: lease=%v ok=%v err=%v key=%q seq=%q", other, ok, err, c.key, c.seqKey)
	}
	if err := other.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Reserved key "seq" must be rejected to avoid colliding with {ggo:lock}:seq.
	if _, ok, err := l.Acquire(t.Context(), "seq", time.Minute); ok || err == nil {
		t.Fatalf("expected reserved key seq rejected, got ok=%v err=%v", ok, err)
	}
}

func TestRedisLocker_ExpiredOwnerCannotReleaseOrRenew(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := new(lockClient)
		l := lockerFor(t, c)
		old := hold(t, l, time.Second)
		time.Sleep(2 * time.Second)
		next := hold(t, l, time.Minute)
		before, expires := c.value, c.expires
		if err := old.Release(t.Context()); !errors.Is(err, ErrLeaseLost) {
			t.Fatalf("stale release %v", err)
		}
		if err := old.Renew(t.Context()); !errors.Is(err, ErrLeaseLost) {
			t.Fatalf("stale renew %v", err)
		}
		if next.Token() <= old.Token() || c.value != before || c.expires != expires {
			t.Fatal("stale owner changed latest lease")
		}
		select {
		case <-old.Lost():
		default:
			t.Fatal("missing loss notification")
		}
		if err := next.Release(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}

func TestRedisLocker_WatchdogStopsOnRelease(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := new(lockClient)
		l := lockerFor(t, c, WithLockWatchdog(true))
		h := hold(t, l, 3*time.Second)
		time.Sleep(4200 * time.Millisecond)
		synctest.Wait()
		if c.renews != 4 {
			t.Fatalf("default watchdog renewed %d times", c.renews)
		}
		if _, ok, err := l.Acquire(t.Context(), "orders", time.Second); ok || err != nil {
			t.Fatalf("watchdog lost ownership: %v", err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() {
				defer func() {
					if r := recover(); r != nil {
						t.Errorf("release panic: %v", r)
					}
				}()
				if err := h.Release(ctx); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		time.Sleep(10 * time.Second)
		synctest.Wait()
		if c.deletes != 1 || c.renews != 4 || c.value != "" {
			t.Fatalf("release: deletes=%d renews=%d value=%q", c.deletes, c.renews, c.value)
		}
		if !errors.Is(h.Renew(t.Context()), ErrLeaseLost) {
			t.Fatal("resurrected released lease")
		}
		select {
		case <-h.Lost():
			t.Fatal("normal release reported as lease loss")
		default:
		}
	})
}

func TestRedisLocker_WatchdogLossAndRetry(t *testing.T) {
	for _, tc := range []string{"mismatch", "outage", "transient", "cancel"} {
		t.Run(tc, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c := new(lockClient)
				var calls atomic.Int32
				l := lockerFor(t, c, WithLockWatchdog(true), WithLockRenewInterval(time.Second), WithLockOnLost(func(k string, token uint64, err error) {
					if k != "orders" || token != 1 || !errors.Is(err, ErrLeaseLost) {
						t.Errorf("loss: %s %d %v", k, token, err)
					}
					calls.Add(1)
					panic("user callback")
				}))
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				lease, ok, err := l.Acquire(ctx, "orders", 4*time.Second)
				if err != nil || !ok {
					t.Fatal(err)
				}
				h := lease
				synctest.Wait()
				c.mu.Lock()
				switch tc {
				case "mismatch":
					c.value = "new:2"
				case "cancel":
					cancel()
				default:
					c.err = errors.New("backend offline")
				}
				c.mu.Unlock()
				time.Sleep(1100 * time.Millisecond)
				synctest.Wait()
				if tc == "transient" {
					c.mu.Lock()
					c.err = nil
					c.mu.Unlock()
				}
				if tc == "mismatch" && calls.Load() != 1 {
					t.Fatal("ownership mismatch must notify immediately")
				}
				if tc == "outage" && calls.Load() != 0 {
					t.Fatal("single network error discarded a valid lease")
				}
				time.Sleep(2600 * time.Millisecond)
				synctest.Wait()
				if tc == "cancel" {
					if c.renews == 0 {
						t.Fatal("watchdog stopped when acquisition context was canceled")
					}
					if err := h.Release(t.Context()); err != nil {
						t.Fatal(err)
					}
					return
				}
				if tc == "transient" {
					if c.renews < 3 || calls.Load() != 0 {
						t.Fatal("renewal did not recover")
					}
					if err := h.Release(t.Context()); err != nil {
						t.Fatal(err)
					}
					return
				}
				select {
				case <-h.Lost():
				default:
					t.Fatal("not notified before expiry")
				}
				if calls.Load() != 1 || !errors.Is(h.Release(t.Context()), ErrLeaseLost) {
					t.Fatal("loss not final")
				}
				if tc == "mismatch" && c.value != "new:2" {
					t.Fatal("deleted successor")
				}
			})
		})
	}
}

func TestRedisLocker_FailClosed(t *testing.T) {
	for _, opt := range []LockerOption{nil, WithLockClient((*redis.Client)(nil)), WithLockPrefix(" "), WithLockPrefix("{bad}"), WithLockRenewInterval(0), WithLockOnLost(nil)} {
		if _, err := NewLocker(WithLockClient(&lockClient{}), opt); err == nil {
			t.Fatal("invalid option")
		}
	}
	if _, err := NewLocker(); err == nil {
		t.Fatal("missing client")
	}
	offline := errors.New("offline")
	c := &lockClient{err: offline}
	l := lockerFor(t, c, WithLockWatchdog(true), WithLockRenewInterval(time.Second))
	if lease, ok, err := l.Acquire(t.Context(), "orders", time.Minute); lease != nil || ok || !errors.Is(err, offline) {
		t.Fatalf("backend: %v %t %v", lease, ok, err)
	}
	c.err = nil
	for _, tc := range []struct {
		key string
		ttl time.Duration
	}{{"", time.Minute}, {"{x}", time.Minute}, {"orders", time.Microsecond}, {"orders", time.Second}} {
		if lease, ok, err := l.Acquire(t.Context(), tc.key, tc.ttl); lease != nil || ok || err == nil {
			t.Fatalf("invalid lock: %v", tc)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, ok, err := l.Acquire(ctx, "orders", time.Minute); ok || !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	c.seq = math.MaxInt64 - 1
	h := hold(t, l, time.Minute)
	if h.Token() != math.MaxInt64 {
		t.Fatalf("max token: %d", h.Token())
	}
	if err := h.Release(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func TestRedisLocker_CanceledDuringAcquire(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c := &lockClient{beforeReply: func(_ context.Context, script string) {
		if script == acquireLua {
			cancel()
		}
	}}
	l := lockerFor(t, c, WithLockWatchdog(true))
	if lease, ok, err := l.Acquire(ctx, "orders", time.Minute); lease != nil || ok || !errors.Is(err, context.Canceled) || c.value != "" {
		t.Fatalf("canceled owner: %v %v %v, key=%q", lease, ok, err, c.value)
	}
}

func TestRedisLocker_ReleaseDrainsWatchdog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		renewed := make(chan struct{})
		drained := make(chan struct{})
		c := &lockClient{beforeReply: func(ctx context.Context, script string) {
			switch script {
			case renewLua:
				close(renewed)
				<-ctx.Done()
				close(drained)
			case releaseLua:
				select {
				case <-drained:
				default:
					t.Error("release raced a pending renewal")
				}
			}
		}}
		h := hold(t, lockerFor(t, c, WithLockWatchdog(true)), 3*time.Second)
		<-renewed
		if err := h.Release(t.Context()); err != nil {
			t.Fatal(err)
		}
		if c.renews != 1 || c.deletes != 1 || c.value != "" {
			t.Fatal("missed cleanup")
		}
	})
}

func TestRedisLocker_RetryReleaseAfterError(t *testing.T) {
	c := new(lockClient)
	h := hold(t, lockerFor(t, c), time.Minute)
	c.err = errors.New("offline")
	if err := h.Release(t.Context()); !errors.Is(err, c.err) {
		t.Fatal(err)
	}
	c.err = nil
	if err := h.Renew(t.Context()); err != nil {
		t.Fatalf("expected renew to succeed after transient release error, got %v", err)
	}
	if err := h.Release(t.Context()); err != nil || c.value != "" {
		t.Fatalf("retry: %v %q", err, c.value)
	}
	if !errors.Is(h.Renew(t.Context()), ErrLeaseLost) {
		t.Fatal("renewed after confirmed release")
	}
}

func TestRedisLocker_WatchdogPanicAndReentrantCallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &lockClient{beforeReply: func(_ context.Context, script string) {
			if script == renewLua {
				panic("Redis hook panic")
			}
		}}
		holder := make(chan LeaseHandle, 1)
		done := make(chan error, 1)
		l := lockerFor(t, c, WithLockWatchdog(true), WithLockOnLost(func(_ string, _ uint64, err error) {
			if !errors.Is(err, ErrLeaseLost) {
				t.Errorf("panic: %v", err)
			}
			done <- (<-holder).Release(t.Context())
		}))
		h := hold(t, l, time.Minute)
		holder <- h
		<-h.Lost()
		if !errors.Is(<-done, ErrLeaseLost) {
			t.Fatal("callback did not observe permanent loss")
		}
	})
}

func TestRedisLocker_ReleaseBoundedByContext(t *testing.T) {
	entered := make(chan struct{})
	releaseRenew := make(chan struct{})
	c := &lockClient{beforeReply: func(_ context.Context, script string) {
		if script == renewLua {
			close(entered)
			<-releaseRenew
		}
	}}
	l := lockerFor(t, c, WithLockWatchdog(true), WithLockRenewInterval(20*time.Millisecond))
	h := hold(t, l, 2*time.Second)
	<-entered
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Millisecond)
	defer cancel()
	if err := h.Release(ctx); !errors.Is(err, context.DeadlineExceeded) {
		close(releaseRenew)
		t.Fatalf("expected Release deadline exceeded while watchdog blocked, got %v", err)
	}
	c.mu.Lock()
	val, dels := c.value, c.deletes
	c.mu.Unlock()
	if val != "" || dels != 1 {
		close(releaseRenew)
		t.Fatalf("expected lock released despite watchdog wait timeout, value=%q deletes=%d", val, dels)
	}
	close(releaseRenew)
	if err := h.Release(t.Context()); err != nil {
		t.Fatalf("expected idempotent Release retry to succeed, got %v", err)
	}
}

func TestRedisLocker_NilContextAndPanicLog(t *testing.T) {
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	c := new(lockClient)
	l := lockerFor(t, c, WithLockOnLost(func(string, uint64, error) {
		panic("boom callback")
	}))
	var nilCtx context.Context
	if _, _, err := l.Acquire(nilCtx, "orders", time.Second); err == nil {
		t.Fatal("expected Acquire to reject nil context")
	}
	h := hold(t, l, time.Second)
	if err := h.Renew(nilCtx); err == nil {
		t.Fatal("expected Renew to reject nil context")
	}
	if err := h.Release(nilCtx); err == nil {
		t.Fatal("expected Release to reject nil context")
	}
	c.mu.Lock()
	c.value = "other:99"
	c.mu.Unlock()
	if err := h.Renew(t.Context()); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("expected ErrLeaseLost, got %v", err)
	}
	logs := buf.String()
	if !strings.Contains(logs, "boom callback") || !strings.Contains(logs, "stack=") {
		t.Fatalf("expected panic and stack trace logged, got %q", logs)
	}
}
