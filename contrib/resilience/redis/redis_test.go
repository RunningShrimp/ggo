package redislimit

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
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
	closed bool
}

func (f *fakeRedis) Ping(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if f.pingFn != nil {
		return f.pingFn(ctx)
	}
	return nil
}
func (f *fakeRedis) Close() error { f.closed = true; return nil }
func (f *fakeRedis) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	return f.evalFn(ctx, script, keys, args...)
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

	// Explicit fail-open logs the error once and returns (true, 0, nil).
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(prev)

	openLim, err := New(WithRate(10), WithBurst(5), WithFailOpen(true), withClient(fr))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	allowed, retry, err := openLim.Allow(context.Background(), "tenant:1")
	if !allowed || retry != 0 || err != nil {
		t.Fatalf("expected fail-open (true, 0, nil), got (%v, %v, %v)", allowed, retry, err)
	}
	if !strings.Contains(buf.String(), down.Error()) {
		t.Fatalf("expected fail-open error logged once, got %q", buf.String())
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
	// Exceeds 365-day Lua 5.1 exact-integer precision horizon.
	if _, err := New(WithRate(1e-8), WithBurst(1), withClient(&fakeRedis{})); err == nil {
		t.Fatal("expected error for rate exceeding Lua 5.1 precision horizon")
	}
	if _, err := New(WithRate(1), WithBurst(366*24*3600), withClient(&fakeRedis{})); err == nil {
		t.Fatal("expected error for burst exceeding Lua 5.1 precision horizon")
	}
}

func TestLimiterDoesNotCloseBorrowedClientOnStop(t *testing.T) {
	fr := &fakeRedis{}
	l, err := New(withClient(fr))
	if err != nil {
		t.Fatal(err)
	}
	if err := l.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if fr.closed {
		t.Fatal("OnStop closed a caller-borrowed client")
	}
	c := redis.NewClient(&redis.Options{Addr: "127.0.0.1:6379"})
	defer func() { _ = c.Close() }()
	l2, err := New(WithClient(c))
	if err != nil {
		t.Fatal(err)
	}
	if err := l2.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("borrowed native client was already closed by OnStop: %v", err)
	}
}

func TestLimiterNilContextRejected(t *testing.T) {
	l, err := New(withClient(&fakeRedis{}))
	if err != nil {
		t.Fatal(err)
	}
	var nilCtx context.Context
	if err := l.OnStart(nilCtx); err == nil {
		t.Fatal("expected OnStart to reject nil context")
	}
	if err := l.Health(nilCtx); err == nil {
		t.Fatal("expected Health to reject nil context")
	}
	if _, _, err := l.Allow(nilCtx, "k"); err == nil {
		t.Fatal("expected Allow to reject nil context")
	}
}
