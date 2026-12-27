// Package resilience provides rate limiting, circuit breaking, retry, and OutboundRoundTripper.
package resilience

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math"
	"net"
	"net/http"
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

func (s spec) valid(lbl string) error {
	if s.burst < 1 || math.IsNaN(s.rate) || math.IsInf(s.rate, 0) || s.rate <= 0 {
		return fmt.Errorf("resilience: invalid %s limit", lbl)
	}
	return nil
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
	return func(c *limiterCfg) error {
		s := spec{rate, burst}
		c.global = &s
		return s.valid("global")
	}
}
func WithKeyLimit(rate float64, burst int) LimiterOption {
	return func(c *limiterCfg) error {
		s := spec{rate, burst}
		c.key = &s
		return s.valid("key")
	}
}
func WithMaxKeys(n int) LimiterOption {
	return func(c *limiterCfg) error {
		if n < 1 {
			return errors.New("resilience: maxKeys < 1")
		}
		c.maxKeys = n
		return nil
	}
}
func WithShards(n int) LimiterOption {
	return func(c *limiterCfg) error {
		if n < 1 {
			return errors.New("resilience: shards < 1")
		}
		c.shards = n
		return nil
	}
}

type shard struct {
	mu      sync.Mutex
	maxKeys int
	spec    spec
	lru     *list.List
	keys    map[string]*list.Element
}

func (s *shard) lookup(key string, now time.Time) (*list.Element, bool) {
	if el, ok := s.keys[key]; ok {
		b := el.Value.(*bucket)
		b.refill(now)
		s.lru.MoveToFront(el)
		return el, true
	}
	return nil, false
}

func (s *shard) evictOrAlloc(key string, now time.Time) (*bucket, time.Duration) {
	if len(s.keys) >= s.maxKeys {
		var victim *list.Element
		var minWait time.Duration
		for el := s.lru.Back(); el != nil; el = el.Prev() {
			tb := el.Value.(*bucket)
			tb.refill(now)
			if tb.tokens >= 1 {
				victim = el
				break
			}
			if w := tb.wait(); minWait == 0 || w < minWait {
				minWait = w
			}
		}
		if victim == nil {
			return nil, minWait
		}
		s.lru.Remove(victim)
		delete(s.keys, victim.Value.(*bucket).key)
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
	for _, o := range opts {
		if o == nil {
			return nil, errors.New("resilience: nil option")
		}
		if err := o(&c); err != nil {
			return nil, err
		}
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
	now, useKey := time.Now(), len(l.shards) > 0 && key != ""
	var s *shard
	var kb *bucket
	if useKey {
		s = l.shardFor(key)
		s.mu.Lock()
		defer s.mu.Unlock()
		if el, ok := s.lookup(key, now); ok {
			kb = el.Value.(*bucket)
			if kb.tokens < 1 {
				return false, kb.wait(), nil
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
	}
	if useKey && kb == nil {
		var w time.Duration
		if kb, w = s.evictOrAlloc(key, now); kb == nil {
			return false, w, nil
		}
	}
	if l.global != nil {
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
	vals := r.Header.Values("X-Forwarded-For")
	for vi := len(vals) - 1; vi >= 0; vi-- {
		parts := strings.Split(vals[vi], ",")
		for i := len(parts) - 1; i >= 0; i-- {
			s := strings.TrimSpace(parts[i])
			ip := net.ParseIP(s)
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
	for _, n := range nets {
		if n != nil && n.Contains(ip) {
			return true
		}
	}
	return false
}

type rateLimitConfig struct{ codec spi.ErrorCodec }
type RateLimitOption func(*rateLimitConfig) error

func WithErrorCodec(codec spi.ErrorCodec) RateLimitOption {
	return func(c *rateLimitConfig) error {
		if contract.IsNil(codec) {
			return errors.New("resilience: nil error codec")
		}
		c.codec = codec
		return nil
	}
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
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("resilience: nil rate limit option")
		}
		if err := opt(&c); err != nil {
			return nil, err
		}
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
	if retryAfter == 0 {
		retryAfter = time.Second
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
