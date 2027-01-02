package redislimit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/redis/go-redis/v9"
)

var (
	// Deprecated: Acquire returns (nil, false, nil) on normal lock contention per spi.Locker.
	ErrLockNotAcquired = errors.New("redislimit: lock not acquired")
	// ErrLeaseLost indicates that the caller no longer owns the distributed lease.
	ErrLeaseLost = errors.New("redislimit: lock lease lost")
)

// GET returns the exact decimal bytes. Lua's numeric INCR result rounds above 2^53.
const acquireLua = `
if redis.call('EXISTS', KEYS[1]) ~= 0 then return {0, 0} end
redis.call('INCR', KEYS[2])
local token = redis.call('GET', KEYS[2])
if token == '0' or string.sub(token, 1, 1) == '-' then
  return redis.error_reply('invalid fencing counter')
end
redis.call('SET', KEYS[1], ARGV[2] .. ':' .. token, 'PX', ARGV[1])
return {1, token}
`

const renewLua = `
if redis.call('GET', KEYS[1]) == ARGV[1] then
  return redis.call('PEXPIRE', KEYS[1], ARGV[2])
end
return 0
`

const releaseLua = `
if redis.call('GET', KEYS[1]) == ARGV[1] then
  return redis.call('DEL', KEYS[1])
end
return 0
`

func randomToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("redislimit: generate lock token: %w", err)
	}
	return hex.EncodeToString(b[:]), nil
}

// LeaseHandle is an alias for spi.Lease. Lost closes on ownership loss and stays
// open after a successful Release.
type LeaseHandle = spi.Lease

type lockerCfg struct {
	client   redis.UniversalClient
	prefix   string
	watchdog bool
	interval time.Duration
	onLost   func(string, uint64, error)
}

// LockerOption configures a Redis-backed spi.Locker.
type LockerOption func(*lockerCfg) error

func validTag(s string) bool {
	return strings.TrimSpace(s) != "" && !strings.ContainsAny(s, "{}")
}

// WithLockPrefix sets the key hash-tag prefix used for lock and sequence keys.
func WithLockPrefix(prefix string) LockerOption {
	return contract.CheckedOption(validTag(prefix), "redislimit: invalid lock prefix", func(c *lockerCfg) {
		c.prefix = prefix
	})
}

// WithLockWatchdog enables renewal until Release runs or the lease is lost.
func WithLockWatchdog(enabled bool) LockerOption {
	return contract.CheckedOption(true, "", func(c *lockerCfg) { c.watchdog = enabled })
}

// WithLockRenewInterval sets the watchdog renewal cadence.
func WithLockRenewInterval(d time.Duration) LockerOption {
	return contract.CheckedOption(d > 0, "redislimit: renewal interval must be positive", func(c *lockerCfg) {
		c.interval = d
	})
}

// WithLockOnLost runs fn once after Lost closes. The callback must return promptly.
func WithLockOnLost(fn func(key string, token uint64, err error)) LockerOption {
	return contract.CheckedOption(fn != nil, "redislimit: nil lock loss callback", func(c *lockerCfg) {
		c.onLost = fn
	})
}

// WithLockClient borrows a client. Enable ContextTimeoutEnabled on the client
// so socket operations respect lease deadlines.
func WithLockClient(rdb redis.UniversalClient) LockerOption {
	return contract.CheckedOption(!contract.IsNil(rdb), "redislimit: nil lock client", func(c *lockerCfg) {
		c.client = rdb
	})
}

// NewLocker creates a Redis spi.Locker issuing monotonically increasing fencing
// tokens from a single hash-tagged sequence key per prefix (<prefix>:seq).
//
// Fencing boundary: correctness requires a single authoritative Redis primary
// with persistence enabled. Asynchronous failover can lose recent writes or
// regress the sequence counter, so the protected store must still atomically
// reject stale fencing tokens on every write.
func NewLocker(opts ...LockerOption) (spi.Locker, error) {
	c := &lockerCfg{prefix: "ggo:lock:"}
	if err := contract.ApplyOptions(c, opts, "redislimit: nil locker option"); err != nil {
		return nil, err
	}
	if c.client == nil {
		return nil, errors.New("redislimit: missing lock client")
	}
	return c, nil
}

// Acquire attempts to acquire key for ttl, returning (nil, false, nil) on contention.
func (c *lockerCfg) Acquire(ctx context.Context, key string, ttl time.Duration) (spi.Lease, bool, error) {
	if ctx == nil {
		return nil, false, errors.New("redislimit: nil context")
	}
	ttl = ttl.Truncate(time.Millisecond)
	if !validTag(key) || key == "seq" || ttl <= 0 || c.watchdog && c.interval >= ttl {
		return nil, false, errors.New("redislimit: invalid lock key, TTL or renewal interval")
	}
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	owner, err := randomToken()
	if err != nil {
		return nil, false, err
	}
	tag := "{" + strings.TrimSuffix(c.prefix, ":") + "}"
	lockKey := tag + ":" + key
	seqKey := tag + ":seq"
	until := time.Now().Add(ttl)
	res, err := c.client.Eval(ctx, acquireLua, []string{lockKey, seqKey}, ttl.Milliseconds(), owner).Slice()
	if err != nil {
		return nil, false, fmt.Errorf("redislimit: acquire: %w", err)
	}
	if len(res) != 2 {
		return nil, false, errors.New("redislimit: invalid acquire reply")
	}
	if res[0] == int64(0) {
		return nil, false, nil
	}
	raw, _ := res[1].(string)
	token, err := strconv.ParseUint(raw, 10, 63)
	if res[0] != int64(1) || err != nil || token == 0 {
		return nil, false, errors.New("redislimit: invalid fencing token")
	}
	if !time.Now().Before(until) {
		return nil, false, ErrLeaseLost
	}
	h := &lease{
		cfg: c, key: key, redisKey: lockKey, value: owner + ":" + raw,
		token: token, ttl: ttl, until: until, lost: make(chan struct{}),
	}
	// Redis may commit the acquisition just before the caller cancels.
	if err := ctx.Err(); err != nil {
		return nil, false, errors.Join(err, h.Release(ctx))
	}
	if c.watchdog {
		interval := c.interval
		if interval == 0 {
			interval = ttl / 3
		}
		watchCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		watchDone := make(chan struct{})
		h.cancel = cancel
		h.watchDone = watchDone
		h.wg.Go(func() {
			defer close(watchDone)
			defer func() {
				if rec := recover(); rec != nil {
					slog.Error("redislimit: watchdog panic",
						"key", h.key, "token", h.token, "panic", rec,
						"stack", string(debug.Stack()))
				}
			}()
			h.watch(watchCtx, interval)
		})
	}
	return h, true, nil
}

type lease struct {
	cfg                  *lockerCfg
	key, redisKey, value string
	token                uint64
	ttl                  time.Duration
	lost                 chan struct{}
	cancel               context.CancelFunc
	watchDone            chan struct{}
	wg                   sync.WaitGroup
	delDone              atomic.Bool

	mu                sync.Mutex
	until             time.Time
	closing, released bool
}

// Token returns the monotonically increasing fencing token for this lease.
func (h *lease) Token() uint64 { return h.token }

// Lost returns a channel closed when ownership loss is detected.
func (h *lease) Lost() <-chan struct{} { return h.lost }

func (h *lease) isLost() bool {
	select {
	case <-h.lost:
		return true
	default:
		return false
	}
}

// finish records loss while serialized with renewal and release, then calls user
// code without the lock held.
func (h *lease) finish(err error) {
	notify := errors.Is(err, ErrLeaseLost) && !h.closing && !h.isLost()
	if notify {
		close(h.lost)
		if h.cancel != nil {
			h.cancel()
		}
	}
	h.mu.Unlock()
	if notify && h.cfg.onLost != nil {
		defer func() {
			if rec := recover(); rec != nil {
				slog.Error("redislimit: onLost callback panic",
					"key", h.key, "token", h.token, "panic", rec,
					"stack", string(debug.Stack()))
			}
		}()
		h.cfg.onLost(h.key, h.token, err)
	}
}

// Renew extends the lease TTL if this handle still owns the Redis lock.
func (h *lease) Renew(ctx context.Context) error {
	if ctx == nil {
		return errors.New("redislimit: nil context")
	}
	return h.renew(ctx, 0)
}

func (h *lease) renew(ctx context.Context, interval time.Duration) (err error) {
	h.mu.Lock()
	defer func() { h.finish(err) }()
	if h.closing || h.released || h.delDone.Load() || h.isLost() {
		return ErrLeaseLost
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	deadline := h.until
	if interval > 0 {
		// Reserve 10% for stopping work, bounded for deliberately late ticks.
		deadline = deadline.Add(-min(h.ttl/10, (h.ttl-interval)/2))
	}
	start := time.Now()
	if !start.Before(deadline) {
		return ErrLeaseLost
	}
	attempt, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	n, err := h.cfg.client.Eval(attempt, renewLua, []string{h.redisKey}, h.value, h.ttl.Milliseconds()).Int64()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		if time.Until(deadline) <= interval {
			return errors.Join(ErrLeaseLost, err)
		}
		return fmt.Errorf("redislimit: renew: %w", err)
	}
	if n != 1 || !time.Now().Before(deadline) {
		return ErrLeaseLost
	}
	h.until = start.Add(h.ttl)
	return nil
}

// Release stops the watchdog and releases the Redis lock using a bounded
// detached cleanup context, even if waiting for the watchdog times out.
func (h *lease) Release(ctx context.Context) (err error) {
	if ctx == nil {
		return errors.New("redislimit: nil context")
	}
	if h.isLost() {
		return ErrLeaseLost
	}
	if h.cancel != nil {
		h.cancel()
		waitCtx := ctx
		if waitCtx.Err() != nil {
			var cancel context.CancelFunc
			waitCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
		}
		select {
		case <-h.watchDone:
		case <-waitCtx.Done():
			waitErr := waitCtx.Err()
			if h.delDone.Load() {
				return waitErr
			}
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			defer cancel()
			n, relErr := h.cfg.client.Eval(cleanup, releaseLua, []string{h.redisKey}, h.value).Int64()
			if relErr != nil {
				return errors.Join(waitErr, fmt.Errorf("redislimit: release: %w", relErr))
			}
			if n == 1 {
				h.delDone.Store(true)
			}
			return waitErr
		}
	}
	h.mu.Lock()
	defer func() { h.finish(err) }()
	if h.released || h.delDone.Load() {
		h.closing, h.released = true, true
		return nil
	}
	if h.isLost() {
		return ErrLeaseLost
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	n, err := h.cfg.client.Eval(cleanup, releaseLua, []string{h.redisKey}, h.value).Int64()
	if err != nil {
		return fmt.Errorf("redislimit: release: %w", err)
	}
	if n != 1 {
		return ErrLeaseLost
	}
	h.delDone.Store(true)
	h.closing, h.released = true, true
	return nil
}

func (h *lease) watch(ctx context.Context, interval time.Duration) {
	defer func() {
		rec := recover()
		if rec != nil {
			slog.Error("redislimit: watchdog panic",
				"key", h.key, "token", h.token, "panic", rec,
				"stack", string(debug.Stack()))
		}
		h.mu.Lock()
		unexpected := rec != nil || (!h.closing && !h.released && !h.isLost() && ctx.Err() == nil)
		if unexpected {
			h.finish(ErrLeaseLost)
			return
		}
		h.mu.Unlock()
	}()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if errors.Is(h.renew(ctx, interval), ErrLeaseLost) {
				return
			}
		}
	}
}
