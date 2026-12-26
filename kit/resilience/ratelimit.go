// Package resilience provides rate limiting, circuit breaking, retry, and OutboundRoundTripper.
package resilience

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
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

func (s *shard) check(key string, now time.Time, take bool) (bool, time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if el, ok := s.keys[key]; ok {
		b := el.Value.(*bucket)
		b.refill(now)
		s.lru.MoveToFront(el)
		if b.tokens < 1 {
			return false, b.wait()
		}
		if take {
			b.tokens--
		}
		return true, 0
	}
	if len(s.keys) >= s.maxKeys {
		tail := s.lru.Back()
		tb := tail.Value.(*bucket)
		tb.refill(now)
		if tb.tokens < 1 {
			return false, tb.wait()
		}
		s.lru.Remove(tail)
		delete(s.keys, tb.key)
	}
	tok := float64(s.spec.burst)
	if take {
		tok--
	}
	s.keys[key] = s.lru.PushFront(&bucket{key: key, tokens: tok, rate: s.spec.rate, burst: float64(s.spec.burst), last: now})
	return true, 0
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

func (l *localLimiter) Allow(_ context.Context, key string) (bool, time.Duration, error) {
	now, useKey := time.Now(), len(l.shards) > 0 && key != ""
	if useKey {
		if ok, wait := l.shardFor(key).check(key, now, false); !ok {
			return false, wait, nil
		}
	}
	if l.global != nil {
		l.gmu.Lock()
		l.global.refill(now)
		if l.global.tokens < 1 {
			w := l.global.wait()
			l.gmu.Unlock()
			return false, w, nil
		}
		l.global.tokens--
		l.gmu.Unlock()
	}
	if useKey {
		if ok, wait := l.shardFor(key).check(key, now, true); !ok {
			if l.global != nil {
				l.gmu.Lock()
				l.global.tokens = min(l.global.burst, l.global.tokens+1)
				l.gmu.Unlock()
			}
			return false, wait, nil
		}
	}
	return true, 0, nil
}

func ClientIP(r *http.Request, trusted []*net.IPNet) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer := net.ParseIP(strings.TrimSpace(host))
	if peer == nil || !inCIDRs(peer, trusted) {
		return strings.TrimSpace(host)
	}
	parts := strings.Split(r.Header.Get("X-Forwarded-For"), ",")
	for i := len(parts) - 1; i >= 0; i-- {
		s := strings.TrimSpace(parts[i])
		if ip := net.ParseIP(s); ip != nil && !inCIDRs(ip, trusted) {
			return s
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

func write429(w http.ResponseWriter, retry time.Duration, msg string) {
	ce := contract.NewError(contract.KindRateLimited, "RATE_LIMITED", msg)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(retry.Seconds())))))
	w.WriteHeader(http.StatusTooManyRequests)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": ce.Code(), "message": ce.Message()}})
}

func RateLimit(lim spi.Limiter, keyFn func(*http.Request) (string, bool)) (func(http.Handler) http.Handler, error) {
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
				http.Error(w, "service unavailable", http.StatusServiceUnavailable)
			} else if !ok {
				write429(w, wait, "rate limit exceeded")
			} else {
				next.ServeHTTP(w, r)
			}
		})
	}, nil
}

func MaxInFlight(limit int, retryAfter time.Duration) (func(http.Handler) http.Handler, error) {
	if limit < 1 || retryAfter < 0 {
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
				write429(w, retryAfter, "too many requests")
			}
		})
	}, nil
}
