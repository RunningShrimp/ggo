// Package redislimit adapts github.com/redis/go-redis/v9 to core/spi.Limiter
// (atomic Lua GCRA rate limiting using Redis server TIME), core/host.Component,
// and core/spi.Locker (fenced leases with optional automatic renewal).
package redislimit

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/redis/go-redis/v9"
)

const (
	defaultName          = "redis-limiter"
	defaultPrefix        = "ggo:rl:"
	maxGCRAHorizonMicros = int64(365 * 24 * time.Hour / time.Microsecond)
)

// gcraLua executes atomic Generic Cell Rate Algorithm using Redis server TIME
// (microseconds) so distributed callers share a single clock.
// KEYS[1]: rate limit key
// ARGV[1]: emission interval (microseconds per token)
// ARGV[2]: burst offset (emission_interval * burst)
// Returns: {allowed (1 or 0), retry_after_micros}
const gcraLua = `
local t = redis.call('TIME')
local now = tonumber(t[1]) * 1000000 + tonumber(t[2])
local emission = tonumber(ARGV[1])
local burst = tonumber(ARGV[2])
local tat = tonumber(redis.call('GET', KEYS[1]) or '0')
if tat < now then
  tat = now
end
local new_tat = tat + emission
local allow_at = new_tat - burst
if allow_at > now then
  return {0, math.ceil(allow_at - now)}
end
local ttl_ms = math.ceil((new_tat - now) / 1000)
if ttl_ms < 1 then ttl_ms = 1 end
redis.call('SET', KEYS[1], string.format('%.0f', new_tat), 'PX', string.format('%.0f', ttl_ms))
return {1, 0}
`

var (
	_ spi.Limiter        = (*Limiter)(nil)
	_ host.Component     = (*Limiter)(nil)
	_ host.Starter       = (*Limiter)(nil)
	_ host.Stopper       = (*Limiter)(nil)
	_ host.HealthChecker = (*Limiter)(nil)
)

type redisClient interface {
	Ping(ctx context.Context) error
	Close() error
	Eval(ctx context.Context, script string, keys []string, args ...any) (any, error)
}

type goRedisAdapter struct {
	rdb redis.UniversalClient
}

// Ping verifies Redis connectivity.
func (a goRedisAdapter) Ping(ctx context.Context) error { return a.rdb.Ping(ctx).Err() }

// Close closes the underlying Redis client.
func (a goRedisAdapter) Close() error { return a.rdb.Close() }

// Eval executes a Lua script on Redis and returns its raw reply.
func (a goRedisAdapter) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	return a.rdb.Eval(ctx, script, keys, args...).Result()
}

// Option configures a Redis GCRA Limiter.
type Option func(*config) error

type config struct {
	name     string
	addr     string
	prefix   string
	rate     float64 // requests per second
	burst    int
	failOpen bool
	client   redisClient
}

// WithName sets the component name reported to host.Host.
func WithName(name string) Option {
	return contract.CheckedOption(name != "", "redislimit: name must be non-empty", func(c *config) { c.name = name })
}

// WithAddr configures a plain unauthenticated TCP Redis address.
// For password auth, TLS, custom timeouts, or cluster/sentinel setups, pass a
// pre-configured client via WithClient.
func WithAddr(addr string) Option {
	return contract.CheckedOption(addr != "", "redislimit: addr must be non-empty", func(c *config) { c.addr = addr })
}

// WithPrefix sets the Redis key prefix for rate-limit buckets.
func WithPrefix(prefix string) Option {
	return contract.CheckedOption(true, "", func(c *config) { c.prefix = prefix })
}

// WithRate sets the steady-state refill rate in requests per second.
func WithRate(rps float64) Option {
	ok := rps > 0 && !math.IsNaN(rps) && !math.IsInf(rps, 0)
	return contract.CheckedOption(ok, "redislimit: rate must be a positive finite number", func(c *config) {
		c.rate = rps
	})
}

// WithBurst sets the maximum burst capacity per key.
func WithBurst(burst int) Option {
	return contract.CheckedOption(burst > 0, "redislimit: burst must be positive", func(c *config) {
		c.burst = burst
	})
}

// WithFailOpen explicitly toggles fail-open behavior on Redis errors.
// When enabled, Allow logs the error once and returns (true, 0, nil).
// The default is false (fail-closed).
func WithFailOpen(failOpen bool) Option {
	return contract.CheckedOption(true, "", func(c *config) { c.failOpen = failOpen })
}

// WithClient borrows a caller-managed Redis client. OnStop will not close it.
func WithClient(rdb redis.UniversalClient) Option {
	return contract.CheckedOption(!contract.IsNil(rdb), "redislimit: client must not be nil", func(c *config) {
		c.client = goRedisAdapter{rdb: rdb}
	})
}

func withClient(cl redisClient) Option {
	return contract.CheckedOption(cl != nil, "redislimit: client must not be nil", func(c *config) {
		c.client = cl
	})
}

// Limiter implements spi.Limiter (GCRA) and host.Component over Redis.
type Limiter struct {
	cfg            config
	emissionMicros int64
	burstMicros    int64
	mu             sync.Mutex
	client         redisClient
	ownedClient    bool
	closed         bool
}

// New constructs a validated Redis GCRA Limiter (defaults to fail-closed).
func New(opts ...Option) (*Limiter, error) {
	cfg := config{
		name:     defaultName,
		prefix:   defaultPrefix,
		rate:     10,
		burst:    10,
		failOpen: false,
	}
	if err := contract.ApplyOptions(&cfg, opts, "redislimit: nil option"); err != nil {
		return nil, err
	}
	if cfg.client == nil && cfg.addr == "" {
		return nil, errors.New("redislimit: either client or addr is required")
	}
	rawEmission := math.Round(1e6 / cfg.rate)
	if rawEmission < 1 {
		rawEmission = 1
	}
	if math.IsNaN(rawEmission) || math.IsInf(rawEmission, 0) || rawEmission >= 0x1p63 {
		return nil, errors.New("redislimit: rate too low (emission interval overflows int64)")
	}
	emission := int64(rawEmission)
	if emission > maxGCRAHorizonMicros {
		return nil, errors.New("redislimit: rate too low (exceeds Lua 5.1 precision horizon)")
	}
	if int64(cfg.burst) > (maxGCRAHorizonMicros-emission)/emission {
		return nil, errors.New("redislimit: rate and burst exceed Lua 5.1 precision horizon")
	}
	return &Limiter{
		cfg:            cfg,
		emissionMicros: emission,
		burstMicros:    emission * int64(cfg.burst),
		client:         cfg.client,
	}, nil
}

// Name returns the configured component name.
func (l *Limiter) Name() string { return l.cfg.name }

// Client returns the current native client without opening a connection.
// Clients created from WithAddr are closed during OnStop; clients injected via
// WithClient remain owned by the caller.
func (l *Limiter) Client() redis.UniversalClient {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	adapter, _ := l.client.(goRedisAdapter)
	return adapter.rdb
}

// OnStart ensures a Redis client exists and verifies connectivity with Ping.
func (l *Limiter) OnStart(ctx context.Context) error {
	if ctx == nil {
		return errors.New("redislimit: nil context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	cl, err := l.ensureClient()
	if err != nil {
		return err
	}
	if err := cl.Ping(ctx); err != nil {
		return fmt.Errorf("redislimit: ping on start: %w", err)
	}
	return nil
}

// OnStop closes the Redis client if it was created by this Limiter.
func (l *Limiter) OnStop(_ context.Context) error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	cl := l.client
	owned := l.ownedClient
	l.mu.Unlock()
	if owned && cl != nil {
		if err := cl.Close(); err != nil {
			return fmt.Errorf("redislimit: close: %w", err)
		}
	}
	return nil
}

// Health pings Redis to verify readiness.
func (l *Limiter) Health(ctx context.Context) error {
	if ctx == nil {
		return errors.New("redislimit: nil context")
	}
	cl, err := l.ensureClient()
	if err != nil {
		return err
	}
	if err := cl.Ping(ctx); err != nil {
		return fmt.Errorf("redislimit: health ping: %w", err)
	}
	return nil
}

// Allow checks GCRA quota for key. On Redis errors with WithFailOpen(true), it
// logs the error once and returns (true, 0, nil); otherwise it returns (false, 0, err).
func (l *Limiter) Allow(ctx context.Context, key string) (bool, time.Duration, error) {
	if ctx == nil {
		return false, 0, errors.New("redislimit: nil context")
	}
	if key == "" {
		return false, 0, errors.New("redislimit: key must be non-empty")
	}
	cl, err := l.ensureClient()
	if err != nil {
		return l.failOrErr(ctx, key, err)
	}
	res, err := cl.Eval(ctx, gcraLua, []string{l.cfg.prefix + key}, l.emissionMicros, l.burstMicros)
	if err != nil {
		return l.failOrErr(ctx, key, fmt.Errorf("redislimit: gcra eval: %w", err))
	}
	vals, ok := res.([]any)
	if !ok || len(vals) != 2 {
		return l.failOrErr(ctx, key, fmt.Errorf("redislimit: unexpected gcra response %T", res))
	}
	allowed, ok1 := vals[0].(int64)
	retryMicros, ok2 := vals[1].(int64)
	if !ok1 || !ok2 {
		return l.failOrErr(ctx, key, errors.New("redislimit: invalid gcra response element types"))
	}
	if allowed == 1 {
		return true, 0, nil
	}
	return false, time.Duration(retryMicros) * time.Microsecond, nil
}

func (l *Limiter) failOrErr(ctx context.Context, key string, err error) (bool, time.Duration, error) {
	if l.cfg.failOpen {
		slog.WarnContext(ctx, "redislimit: fail-open on error", "key", key, "err", err)
		return true, 0, nil
	}
	return false, 0, err
}

func (l *Limiter) ensureClient() (redisClient, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil, errors.New("redislimit: limiter closed")
	}
	if l.client != nil {
		return l.client, nil
	}
	rdb := redis.NewClient(&redis.Options{Addr: l.cfg.addr})
	l.client = goRedisAdapter{rdb: rdb}
	l.ownedClient = true
	return l.client, nil
}
