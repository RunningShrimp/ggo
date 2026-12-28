// Package redislimit adapts github.com/redis/go-redis/v9 to core/spi.Limiter
// (atomic Lua GCRA rate limiting using Redis server TIME), core/host.Component,
// and spi.Locker (fenced leases with optional automatic renewal).
package redislimit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/redis/go-redis/v9"
)

const (
	defaultName   = "redis-limiter"
	defaultPrefix = "ggo:rl:"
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

// unlockLua releases a lock only if the caller still owns the token.
const unlockLua = `
if redis.call('GET', KEYS[1]) == ARGV[1] then
  return redis.call('DEL', KEYS[1])
end
return 0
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
	SetNX(ctx context.Context, key string, value any, expiration time.Duration) (bool, error)
}

type goRedisAdapter struct {
	rdb redis.UniversalClient
}

func (a goRedisAdapter) Ping(ctx context.Context) error { return a.rdb.Ping(ctx).Err() }
func (a goRedisAdapter) Close() error                   { return a.rdb.Close() }
func (a goRedisAdapter) Eval(ctx context.Context, script string, keys []string, args ...any) (any, error) {
	return a.rdb.Eval(ctx, script, keys, args...).Result()
}
func (a goRedisAdapter) SetNX(ctx context.Context, key string, value any, expiration time.Duration) (bool, error) {
	return a.rdb.SetNX(ctx, key, value, expiration).Result()
}

// Option configures a Redis GCRA Limiter and Lock provider.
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

func WithName(name string) Option {
	return func(c *config) error {
		if name == "" {
			return errors.New("redislimit: name must be non-empty")
		}
		c.name = name
		return nil
	}
}

func WithAddr(addr string) Option {
	return func(c *config) error {
		if addr == "" {
			return errors.New("redislimit: addr must be non-empty")
		}
		c.addr = addr
		return nil
	}
}

func WithPrefix(prefix string) Option {
	return func(c *config) error {
		c.prefix = prefix
		return nil
	}
}

func WithRate(rps float64) Option {
	return func(c *config) error {
		if rps <= 0 || math.IsNaN(rps) || math.IsInf(rps, 0) {
			return errors.New("redislimit: rate must be a positive finite number")
		}
		c.rate = rps
		return nil
	}
}

func WithBurst(burst int) Option {
	return func(c *config) error {
		if burst <= 0 {
			return errors.New("redislimit: burst must be positive")
		}
		c.burst = burst
		return nil
	}
}

// WithFailOpen explicitly toggles fail-open behavior on Redis errors.
// The default is false (fail-closed).
func WithFailOpen(failOpen bool) Option {
	return func(c *config) error {
		c.failOpen = failOpen
		return nil
	}
}

func WithClient(rdb redis.UniversalClient) Option {
	return func(c *config) error {
		if contract.IsNil(rdb) {
			return errors.New("redislimit: client must not be nil")
		}
		c.client = goRedisAdapter{rdb: rdb}
		return nil
	}
}

func withClient(cl redisClient) Option {
	return func(c *config) error {
		if cl == nil {
			return errors.New("redislimit: client must not be nil")
		}
		c.client = cl
		return nil
	}
}

// Limiter implements spi.Limiter (GCRA), host.Component, and TryLock.
type Limiter struct {
	cfg            config
	emissionMicros int64
	burstMicros    int64
	mu             sync.Mutex
	client         redisClient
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
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("redislimit: nil option")
		}
		if err := opt(&cfg); err != nil {
			return nil, err
		}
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
	if int64(cfg.burst) > math.MaxInt64/emission {
		return nil, errors.New("redislimit: rate and burst overflow int64")
	}
	return &Limiter{
		cfg:            cfg,
		emissionMicros: emission,
		burstMicros:    emission * int64(cfg.burst),
		client:         cfg.client,
	}, nil
}

func (l *Limiter) Name() string { return l.cfg.name }

// Client returns the current native client without opening a connection.
// The limiter owns the client and closes it during OnStop.
func (l *Limiter) Client() redis.UniversalClient {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	adapter, _ := l.client.(goRedisAdapter)
	return adapter.rdb
}

func (l *Limiter) OnStart(ctx context.Context) error {
	cl, err := l.ensureClient()
	if err != nil {
		return err
	}
	if err := cl.Ping(ctx); err != nil {
		return fmt.Errorf("redislimit: ping on start: %w", err)
	}
	return nil
}

func (l *Limiter) OnStop(_ context.Context) error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
	l.closed = true
	cl := l.client
	l.mu.Unlock()
	if cl != nil {
		if err := cl.Close(); err != nil {
			return fmt.Errorf("redislimit: close: %w", err)
		}
	}
	return nil
}

func (l *Limiter) Health(ctx context.Context) error {
	cl, err := l.ensureClient()
	if err != nil {
		return err
	}
	if err := cl.Ping(ctx); err != nil {
		return fmt.Errorf("redislimit: health ping: %w", err)
	}
	return nil
}

// Allow checks GCRA quota for key. On Redis errors, returns (cfg.failOpen, 0, err).
func (l *Limiter) Allow(ctx context.Context, key string) (bool, time.Duration, error) {
	if key == "" {
		return false, 0, errors.New("redislimit: key must be non-empty")
	}
	cl, err := l.ensureClient()
	if err != nil {
		return l.cfg.failOpen, 0, err
	}
	res, err := cl.Eval(ctx, gcraLua, []string{l.cfg.prefix + key}, l.emissionMicros, l.burstMicros)
	if err != nil {
		return l.cfg.failOpen, 0, fmt.Errorf("redislimit: gcra eval: %w", err)
	}
	vals, ok := res.([]any)
	if !ok || len(vals) != 2 {
		return l.cfg.failOpen, 0, fmt.Errorf("redislimit: unexpected gcra response %T", res)
	}
	allowed, ok1 := vals[0].(int64)
	retryMicros, ok2 := vals[1].(int64)
	if !ok1 || !ok2 {
		return l.cfg.failOpen, 0, errors.New("redislimit: invalid gcra response element types")
	}
	if allowed == 1 {
		return true, 0, nil
	}
	return false, time.Duration(retryMicros) * time.Microsecond, nil
}

// Lock represents an acquired distributed idempotency lock tied to an owner token.
type Lock struct {
	client redisClient
	key    string
	token  string
}

// Unlock releases the lock only if this caller still owns its token.
//
// Deprecated: use spi.Lease.Release on leases obtained from NewLocker.
func (lk *Lock) Unlock(ctx context.Context) error {
	if lk == nil || lk.client == nil {
		return nil
	}
	if _, err := lk.client.Eval(ctx, unlockLua, []string{lk.key}, lk.token); err != nil {
		return fmt.Errorf("redislimit: unlock %s: %w", lk.key, err)
	}
	return nil
}

// TryLock attempts to acquire an idempotency lock with a unique random owner token.
//
// Deprecated: use NewLocker implementing spi.Locker.
func (l *Limiter) TryLock(ctx context.Context, key string, ttl time.Duration) (*Lock, bool, error) {
	if key == "" || ttl <= 0 {
		return nil, false, errors.New("redislimit: key must be non-empty and ttl must be positive")
	}
	cl, err := l.ensureClient()
	if err != nil {
		return nil, false, err
	}
	token, err := randomToken()
	if err != nil {
		return nil, false, err
	}
	fullKey := l.cfg.prefix + key
	ok, err := cl.SetNX(ctx, fullKey, token, ttl)
	if err != nil {
		return nil, false, fmt.Errorf("redislimit: trylock %s: %w", fullKey, err)
	}
	if !ok {
		return nil, false, nil
	}
	return &Lock{client: cl, key: fullKey, token: token}, true, nil
}

func randomToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("redislimit: generate lock token: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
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
	return l.client, nil
}
