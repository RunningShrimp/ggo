// Package resilience provides rate limiting, circuit breaking, retry, and OutboundRoundTripper.
package resilience

import (
	"container/list"
	"context"
	"errors"
	"hash/fnv"
	"log/slog"
	"math"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
)

type spec struct {
	rate  float64
	burst int
}

func validLimit(rate float64, burst int) bool {
	return burst > 0 && rate > 0 && !math.IsInf(rate, 0)
}

type bucket struct {
	key          string
	tokens, rate float64
	burst        float64
	last         time.Time
}

func (b *bucket) refill(now time.Time) {
	if dt := now.Sub(b.last).Seconds(); dt > 0 {
		b.tokens, b.last = min(b.burst, b.tokens+dt*b.rate), now
	}
}
func (b *bucket) wait() time.Duration {
	if b.tokens >= 1 {
		return 0
	}
	return time.Duration(math.Ceil((1 - b.tokens) / b.rate * float64(time.Second)))
}

type LimiterOption func(*limiterCfg) error
type limiterCfg struct {
	global, key     *spec
	maxKeys, shards int
}

func WithGlobal(rate float64, burst int) LimiterOption {
	return contract.CheckedOption(validLimit(rate, burst), "resilience: invalid global limit", func(c *limiterCfg) { c.global = &spec{rate, burst} })
}
func WithKeyLimit(rate float64, burst int) LimiterOption {
	return contract.CheckedOption(validLimit(rate, burst), "resilience: invalid key limit", func(c *limiterCfg) { c.key = &spec{rate, burst} })
}
func WithMaxKeys(n int) LimiterOption {
	return contract.CheckedOption(n >= 1, "resilience: maxKeys < 1", func(c *limiterCfg) { c.maxKeys = n })
}
func WithShards(n int) LimiterOption {
	return contract.CheckedOption(n >= 1, "resilience: shards < 1", func(c *limiterCfg) { c.shards = n })
}

type shard struct {
	mu      sync.Mutex
	maxKeys int
	spec    spec
	lru     *list.List
	keys    map[string]*list.Element
}

func (s *shard) evictOrAlloc(key string, now time.Time) (*bucket, time.Duration) {
	if len(s.keys) >= s.maxKeys {
		var minWait time.Duration
		for el := s.lru.Back(); el != nil; el = el.Prev() {
			tb := el.Value.(*bucket)
			tb.refill(now)
			if tb.tokens >= tb.burst {
				s.lru.Remove(el)
				delete(s.keys, tb.key)
				break
			}
			if w := time.Duration(math.Ceil((tb.burst - tb.tokens) / tb.rate * float64(time.Second))); minWait == 0 || w < minWait {
				minWait = w
			}
		}
		if len(s.keys) >= s.maxKeys {
			return nil, minWait
		}
	}
	b := &bucket{key: key, tokens: float64(s.spec.burst), rate: s.spec.rate, burst: float64(s.spec.burst), last: now}
	s.keys[key] = s.lru.PushFront(b)
	return b, 0
}

type localLimiter struct {
	gmu    sync.Mutex
	global *bucket
	shards []shard
}

func NewLocalLimiter(opts ...LimiterOption) (spi.Limiter, error) {
	c := limiterCfg{maxKeys: 100_000, shards: 16}
	if err := contract.ApplyOptions(&c, opts, "resilience: nil option"); err != nil {
		return nil, err
	}
	if c.global == nil && c.key == nil {
		return nil, errors.New("resilience: limiter requires global or key limit")
	}
	l, now := &localLimiter{}, time.Now()
	if c.global != nil {
		l.global = &bucket{tokens: float64(c.global.burst), rate: c.global.rate, burst: float64(c.global.burst), last: now}
	}
	if c.key != nil {
		per := max(1, (c.maxKeys+c.shards-1)/c.shards)
		l.shards = make([]shard, c.shards)
		for i := range l.shards {
			l.shards[i] = shard{maxKeys: per, spec: *c.key, lru: list.New(), keys: map[string]*list.Element{}}
		}
	}
	return l, nil
}

func (l *localLimiter) shardFor(key string) *shard {
	h := fnv.New64a()
	_, _ = h.Write([]byte(key))
	return &l.shards[h.Sum64()%uint64(len(l.shards))]
}

// Allow enforces strict lock order (shard.mu -> gmu) with zero speculative burn.
func (l *localLimiter) Allow(_ context.Context, key string) (bool, time.Duration, error) {
	now := time.Now()
	var s *shard
	var kb *bucket
	if len(l.shards) > 0 {
		s = l.shardFor(key)
		s.mu.Lock()
		defer s.mu.Unlock()
		if el := s.keys[key]; el != nil {
			s.lru.MoveToFront(el)
			kb = el.Value.(*bucket)
			kb.refill(now)
			if kb.tokens < 1 {
				return false, kb.wait(), nil
			}
		} else {
			var w time.Duration
			if kb, w = s.evictOrAlloc(key, now); kb == nil {
				return false, w, nil
			}
		}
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
	if kb != nil {
		kb.tokens--
	}
	return true, 0, nil
}

func ClientIP(r *http.Request, trusted []*net.IPNet) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer := net.ParseIP(strings.TrimSpace(host))
	if peer == nil {
		return strings.TrimSpace(host)
	}
	if !inCIDRs(peer, trusted) {
		return peer.String()
	}
	for _, value := range slices.Backward(r.Header.Values("X-Forwarded-For")) {
		for _, part := range slices.Backward(strings.Split(value, ",")) {
			ip := net.ParseIP(strings.TrimSpace(part))
			if ip == nil {
				return peer.String() // Fail closed on malformed hop.
			}
			if !inCIDRs(ip, trusted) {
				return ip.String()
			}
		}
	}
	return peer.String()
}

func inCIDRs(ip net.IP, nets []*net.IPNet) bool {
	return slices.ContainsFunc(nets, func(n *net.IPNet) bool { return n != nil && n.Contains(ip) })
}

type rateLimitConfig struct{ codec spi.ErrorCodec }
type RateLimitOption func(*rateLimitConfig) error

func WithErrorCodec(codec spi.ErrorCodec) RateLimitOption {
	return contract.CheckedOption(!contract.IsNil(codec), "resilience: nil error codec", func(c *rateLimitConfig) { c.codec = codec })
}

func writeFailure(w http.ResponseWriter, r *http.Request, codec spi.ErrorCodec, kind contract.ErrorKind, retry time.Duration, msg string) {
	if kind == contract.KindRateLimited {
		w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(retry.Seconds())))))
	}
	ctx := r.Context()
	ce := contract.NewError(kind, "", msg)
	if err := codec.EncodeError(w, r, ce, ce.HTTPStatus(), contract.RequestIDFromContext(ctx), contract.TraceIDFromContext(ctx)); err != nil {
		slog.ErrorContext(ctx, "resilience: encode error failed", "err", err)
		w.WriteHeader(ce.HTTPStatus())
	}
}

func RateLimit(lim spi.Limiter, keyFn func(*http.Request) (string, bool)) (func(http.Handler) http.Handler, error) {
	return RateLimitWithOptions(lim, keyFn)
}
func RateLimitWithOptions(lim spi.Limiter, keyFn func(*http.Request) (string, bool), opts ...RateLimitOption) (func(http.Handler) http.Handler, error) {
	c := rateLimitConfig{codec: spi.NewJSONErrorCodec()}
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

func MaxInFlight(limit int, retryAfter time.Duration) (func(http.Handler) http.Handler, error) {
	return MaxInFlightWithCodec(limit, retryAfter, spi.NewJSONErrorCodec())
}
func MaxInFlightWithCodec(limit int, retryAfter time.Duration, codec spi.ErrorCodec) (func(http.Handler) http.Handler, error) {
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
