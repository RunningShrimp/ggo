// Package resilience provides rate limiting, circuit breaking, retry, and OutboundRoundTripper.
package resilience

import (
	"container/list"
	"context"
	"errors"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
)

const maxEvictScan = 32

type spec struct {
	rate  float64
	burst int
}

func validLimit(rate float64, burst int) bool {
	return burst > 0 && rate > 0 && !math.IsInf(rate, 0)
}

func safeWaitDuration(deficit, rate float64) time.Duration {
	if deficit <= 0 {
		return 0
	}
	secs := deficit / rate
	if math.IsNaN(secs) || math.IsInf(secs, 0) || secs >= float64(math.MaxInt64)/float64(time.Second) {
		return math.MaxInt64
	}
	d := math.Ceil(secs * float64(time.Second))
	if d >= float64(math.MaxInt64) {
		return math.MaxInt64
	}
	if d < 1 {
		return 1
	}
	return time.Duration(d)
}

type bucket struct {
	key    string
	tokens float64
	rate   float64
	burst  float64
	last   time.Time
}

func (b *bucket) refill(now time.Time) {
	if dt := now.Sub(b.last).Seconds(); dt > 0 {
		b.tokens = min(b.burst, b.tokens+dt*b.rate)
		b.last = now
	}
}

func (b *bucket) wait() time.Duration {
	if b.tokens >= 1 {
		return 0
	}
	return safeWaitDuration(1-b.tokens, b.rate)
}

// LimiterOption configures a local token-bucket limiter.
type LimiterOption func(*limiterCfg) error

type limiterCfg struct {
	global  *spec
	key     *spec
	maxKeys int
	shards  int
}

// WithGlobal configures a process-wide global token bucket.
func WithGlobal(rate float64, burst int) LimiterOption {
	return contract.CheckedOption(validLimit(rate, burst), "resilience: invalid global limit", func(c *limiterCfg) {
		c.global = &spec{rate: rate, burst: burst}
	})
}

// WithKeyLimit configures a per-key token bucket.
func WithKeyLimit(rate float64, burst int) LimiterOption {
	return contract.CheckedOption(validLimit(rate, burst), "resilience: invalid key limit", func(c *limiterCfg) {
		c.key = &spec{rate: rate, burst: burst}
	})
}

// WithMaxKeys sets the maximum number of tracked per-key buckets across all shards.
func WithMaxKeys(n int) LimiterOption {
	return contract.CheckedOption(n >= 1, "resilience: maxKeys < 1", func(c *limiterCfg) { c.maxKeys = n })
}

// WithShards sets the number of shards used to partition per-key buckets.
func WithShards(n int) LimiterOption {
	return contract.CheckedOption(n >= 1, "resilience: shards < 1", func(c *limiterCfg) { c.shards = n })
}

type shard struct {
	mu          sync.Mutex
	maxKeys     int
	spec        spec
	lru         *list.List
	evictCursor *list.Element
	keys        map[string]*list.Element
}

func (s *shard) evictOrAlloc(key string, now time.Time) (*bucket, time.Duration) {
	if len(s.keys) >= s.maxKeys {
		var minWait time.Duration
		evicted := false
		inspect := func(el *list.Element) bool {
			tb := el.Value.(*bucket)
			tb.refill(now)
			if tb.tokens >= tb.burst {
				if s.evictCursor == el {
					s.evictCursor = el.Prev()
				}
				s.lru.Remove(el)
				delete(s.keys, tb.key)
				evicted = true
				return true
			}
			w := safeWaitDuration(tb.burst-tb.tokens, tb.rate)
			if minWait == 0 || w < minWait {
				minWait = w
			}
			return false
		}

		// Bound lock-held scan work per call: check LRU tail, then advance a rotating cursor.
		tailBudget := maxEvictScan / 2
		el := s.lru.Back()
		scanned := 0
		for el != nil && scanned < tailBudget {
			prev := el.Prev()
			if inspect(el) {
				break
			}
			el = prev
			scanned++
		}
		if !evicted && el != nil {
			cur := s.evictCursor
			if cur == nil {
				cur = el
			}
			for cur != nil && scanned < maxEvictScan {
				prev := cur.Prev()
				if inspect(cur) {
					break
				}
				cur = prev
				scanned++
			}
			s.evictCursor = cur
		} else if !evicted {
			s.evictCursor = nil
		}
		if len(s.keys) >= s.maxKeys {
			return nil, minWait
		}
	}
	b := &bucket{
		key:    key,
		tokens: float64(s.spec.burst),
		rate:   s.spec.rate,
		burst:  float64(s.spec.burst),
		last:   now,
	}
	s.keys[key] = s.lru.PushFront(b)
	return b, 0
}

type localLimiter struct {
	gmu    sync.Mutex
	global *bucket
	shards []shard
}

// NewLocalLimiter constructs a sharded in-memory token-bucket spi.Limiter.
func NewLocalLimiter(opts ...LimiterOption) (spi.Limiter, error) {
	c := limiterCfg{maxKeys: 100_000, shards: 16}
	if err := contract.ApplyOptions(&c, opts, "resilience: nil option"); err != nil {
		return nil, err
	}
	if c.global == nil && c.key == nil {
		return nil, errors.New("resilience: limiter requires global or key limit")
	}
	l := &localLimiter{}
	now := time.Now()
	if c.global != nil {
		l.global = &bucket{
			tokens: float64(c.global.burst),
			rate:   c.global.rate,
			burst:  float64(c.global.burst),
			last:   now,
		}
	}
	if c.key != nil {
		per := max(1, (c.maxKeys+c.shards-1)/c.shards)
		l.shards = make([]shard, c.shards)
		for i := range l.shards {
			l.shards[i] = shard{
				maxKeys: per,
				spec:    *c.key,
				lru:     list.New(),
				keys:    map[string]*list.Element{},
			}
		}
	}
	return l, nil
}

func (l *localLimiter) shardFor(key string) *shard {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	var h uint64 = offset64
	for i := range len(key) {
		h ^= uint64(key[i])
		h *= prime64
	}
	return &l.shards[h%uint64(len(l.shards))]
}

// Allow enforces strict lock order (shard.mu -> gmu) with zero speculative burn.
// For new keys, the global bucket is checked before allocating or evicting shard entries.
func (l *localLimiter) Allow(ctx context.Context, key string) (bool, time.Duration, error) {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return false, 0, err
		}
	}
	now := time.Now()
	if len(l.shards) == 0 {
		l.gmu.Lock()
		defer l.gmu.Unlock()
		l.global.refill(now)
		if l.global.tokens < 1 {
			return false, l.global.wait(), nil
		}
		l.global.tokens--
		return true, 0, nil
	}

	s := l.shardFor(key)
	s.mu.Lock()
	defer s.mu.Unlock()
	if el := s.keys[key]; el != nil {
		if s.evictCursor == el {
			s.evictCursor = el.Prev()
		}
		s.lru.MoveToFront(el)
		kb := el.Value.(*bucket)
		kb.refill(now)
		if kb.tokens < 1 {
			return false, kb.wait(), nil
		}
		if l.global != nil {
			l.gmu.Lock()
			defer l.gmu.Unlock()
			l.global.refill(now)
			if l.global.tokens < 1 {
				return false, l.global.wait(), nil
			}
			l.global.tokens--
		}
		kb.tokens--
		return true, 0, nil
	}

	if l.global != nil {
		l.gmu.Lock()
		defer l.gmu.Unlock()
		l.global.refill(now)
		if l.global.tokens < 1 {
			return false, l.global.wait(), nil
		}
		kb, w := s.evictOrAlloc(key, now)
		if kb == nil {
			return false, w, nil
		}
		l.global.tokens--
		kb.tokens--
		return true, 0, nil
	}

	kb, w := s.evictOrAlloc(key, now)
	if kb == nil {
		return false, w, nil
	}
	kb.tokens--
	return true, 0, nil
}

func parseAddr(raw string) (netip.Addr, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return netip.Addr{}, false
	}
	if addr, err := netip.ParseAddr(s); err == nil {
		return addr.WithZone("").Unmap(), true
	}
	host, _, err := net.SplitHostPort(s)
	if err != nil {
		return netip.Addr{}, false
	}
	addr, err := netip.ParseAddr(strings.TrimSpace(host))
	if err != nil {
		return netip.Addr{}, false
	}
	return addr.WithZone("").Unmap(), true
}

// ClientIP returns the rightmost untrusted client IP from X-Forwarded-For when
// RemoteAddr belongs to trusted proxies, failing closed to the peer IP on malformed hops.
func ClientIP(r *http.Request, trusted []*net.IPNet) string {
	if r == nil {
		return ""
	}
	peer, ok := parseAddr(r.RemoteAddr)
	if !ok {
		host, _, err := net.SplitHostPort(r.RemoteAddr)
		if err != nil {
			return strings.TrimSpace(r.RemoteAddr)
		}
		return strings.TrimSpace(host)
	}
	if !inCIDRs(peer, trusted) {
		return peer.String()
	}
	for _, value := range slices.Backward(r.Header.Values("X-Forwarded-For")) {
		for _, part := range slices.Backward(strings.Split(value, ",")) {
			ip, ok := parseAddr(part)
			if !ok {
				return peer.String() // Fail closed on malformed hop.
			}
			if !inCIDRs(ip, trusted) {
				return ip.String()
			}
		}
	}
	return peer.String()
}

func inCIDRs(addr netip.Addr, nets []*net.IPNet) bool {
	ip := net.IP(addr.AsSlice())
	return slices.ContainsFunc(nets, func(n *net.IPNet) bool { return n != nil && n.Contains(ip) })
}

type rateLimitConfig struct {
	codec httpx.ErrorCodec
}

// RateLimitOption configures HTTP rate limiting middleware.
type RateLimitOption func(*rateLimitConfig) error

// WithErrorCodec overrides the httpx.ErrorCodec used for rate-limit and unavailability responses.
func WithErrorCodec(codec httpx.ErrorCodec) RateLimitOption {
	ok := !contract.IsNil(codec)
	return contract.CheckedOption(ok, "resilience: nil error codec", func(c *rateLimitConfig) { c.codec = codec })
}

type committedWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *committedWriter) WriteHeader(code int) { w.wrote = true; w.ResponseWriter.WriteHeader(code) }
func (w *committedWriter) Write(p []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(p)
}
func (w *committedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func writeFailure(
	w http.ResponseWriter,
	r *http.Request,
	codec httpx.ErrorCodec,
	kind contract.ErrorKind,
	retry time.Duration,
	msg string,
) {
	if kind == contract.KindRateLimited {
		secs := math.Ceil(retry.Seconds())
		if secs >= float64(math.MaxInt32) {
			secs = math.MaxInt32
		}
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(secs))))
	}
	ctx := r.Context()
	ce := contract.NewError(kind, "", msg)
	cw := &committedWriter{ResponseWriter: w}
	err := codec.EncodeError(
		cw,
		r,
		ce,
		ce.HTTPStatus(),
		contract.RequestIDFromContext(ctx),
		contract.TraceIDFromContext(ctx),
	)
	if err != nil {
		slog.ErrorContext(ctx, "resilience: encode error failed", "err", err)
		if !cw.wrote {
			w.WriteHeader(ce.HTTPStatus())
		}
	}
}

// RateLimit returns HTTP middleware that enforces lim using keys produced by keyFn.
func RateLimit(lim spi.Limiter, keyFn func(*http.Request) (string, bool)) (func(http.Handler) http.Handler, error) {
	return RateLimitWithOptions(lim, keyFn)
}

// RateLimitWithOptions returns HTTP middleware enforcing lim with optional configuration.
// Limiter errors fail closed with HTTP 503.
func RateLimitWithOptions(
	lim spi.Limiter,
	keyFn func(*http.Request) (string, bool),
	opts ...RateLimitOption,
) (func(http.Handler) http.Handler, error) {
	c := rateLimitConfig{codec: httpx.NewJSONErrorCodec()}
	if err := contract.ApplyOptions(&c, opts, "resilience: nil rate limit option"); err != nil {
		return nil, err
	}
	if contract.IsNil(lim) {
		return nil, errors.New("resilience: nil limiter")
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var key string
			if keyFn != nil {
				var ok bool
				if key, ok = keyFn(r); !ok {
					next.ServeHTTP(w, r)
					return
				}
			}
			if ok, wait, err := lim.Allow(r.Context(), key); err != nil {
				slog.ErrorContext(r.Context(), "resilience: limiter failed", "err", err)
				writeFailure(w, r, c.codec, contract.KindUnavailable, 0, "service unavailable")
			} else if !ok {
				writeFailure(w, r, c.codec, contract.KindRateLimited, wait, "rate limit exceeded")
			} else {
				next.ServeHTTP(w, r)
			}
		})
	}, nil
}

// MaxInFlight returns HTTP middleware limiting concurrent in-flight requests to limit.
func MaxInFlight(limit int, retryAfter time.Duration) (func(http.Handler) http.Handler, error) {
	return MaxInFlightWithCodec(limit, retryAfter, httpx.NewJSONErrorCodec())
}

// MaxInFlightWithCodec returns HTTP middleware limiting concurrent in-flight requests using codec.
func MaxInFlightWithCodec(
	limit int,
	retryAfter time.Duration,
	codec httpx.ErrorCodec,
) (func(http.Handler) http.Handler, error) {
	if limit < 1 || retryAfter < 0 || contract.IsNil(codec) {
		return nil, errors.New("resilience: invalid MaxInFlight")
	}
	sem := make(chan struct{}, limit)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
				next.ServeHTTP(w, r)
			default:
				writeFailure(w, r, codec, contract.KindRateLimited, retryAfter, "too many requests")
			}
		})
	}, nil
}
