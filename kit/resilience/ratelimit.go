package resilience

import (
	"container/list"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core"
)

// tokenBucket 是惰性补充的令牌桶：每次 Allow 按流逝时间补桶。
// bucket 携带自身互斥，桶表整体另有 RWMutex 保护 map 与 LRU。
type tokenBucket struct {
	mu       sync.Mutex
	tokens   float64
	last     time.Time
	rate     float64 // 每秒补充令牌数
	burst    float64 // 桶容量
	maxBurst int
}

func newTokenBucket(rate float64, burst int, now time.Time) *tokenBucket {
	return &tokenBucket{tokens: float64(burst), last: now, rate: rate, burst: float64(burst), maxBurst: burst}
}

// allow 消耗一个令牌；不足则返回 false 且不透支。
func (b *tokenBucket) allow(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	elapsed := now.Sub(b.last).Seconds()
	if elapsed > 0 {
		b.tokens += elapsed * b.rate
		if b.tokens > b.burst {
			b.tokens = b.burst
		}
		b.last = now
	}
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// RateLimitConfig 描述限流配置：全局桶 + 可选按 Key 桶（租户/IP）。
// 按 Key 限流强制使用有界 LRU 桶表，防止伪造海量 Key 导致内存 OOM。
type RateLimitConfig struct {
	// Global 非 nil 时启用全局令牌桶（每秒补充 Rate 个，桶容量 Burst）。
	Global *BucketSpec
	// KeyFunc 非 nil 时按返回的 Key 限流；返回 false 表示该请求不限流。
	// 典型实现：按 core.Principal 租户或 r.RemoteAddr 的 IP。
	KeyFunc func(*http.Request) (string, bool)
	// KeyLimit 是每个 Key 的桶规格。
	KeyLimit BucketSpec
	// MaxKeys 限制活跃 Key 数（有界 LRU，默认 100000，超出逐出最久未用桶）。
	MaxKeys int
	// RetryAfter 写入 429 响应的 Retry-After 秒数（缺省 1s）。
	RetryAfter time.Duration
}

// BucketSpec 是单个令牌桶规格：Rate 每秒补充令牌数；Burst 桶容量。
// Burst 必须 >= 1；Rate 必须 > 0。
type BucketSpec struct {
	Rate  float64
	Burst int
}

func (s BucketSpec) validate(what string) error {
	if s.Burst < 1 {
		return fmt.Errorf("resilience: %s burst must be >= 1, got %d", what, s.Burst)
	}
	if math.IsNaN(s.Rate) || math.IsInf(s.Rate, 0) || s.Rate <= 0 {
		return fmt.Errorf("resilience: %s rate must be a finite number > 0, got %g", what, s.Rate)
	}
	return nil
}

func retryAfterSeconds(d time.Duration) string {
	secs := int(math.Ceil(d.Seconds()))
	if secs < 1 {
		secs = 1
	}
	return strconv.Itoa(secs)
}

func writeRateLimited(w http.ResponseWriter, retryAfter time.Duration, msg string) {
	ge := core.NewError(core.KindRateLimited, "RATE_LIMITED", msg)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Retry-After", retryAfterSeconds(retryAfter))
	w.WriteHeader(http.StatusTooManyRequests)
	_ = json.NewEncoder(w).Encode(struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}{
		Error: struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		}{
			Code:    ge.Code,
			Message: ge.Message,
		},
	})
}

const defaultRateLimitMaxKeys = 100_000

// RateLimit 返回令牌桶限流中间件（docs/design/02 §3.1）。
// 至少配置 Global 或 KeyFunc 之一，否则构造期报错。
func RateLimit(cfg RateLimitConfig) (core.Middleware, error) {
	if cfg.Global == nil && cfg.KeyFunc == nil {
		return nil, fmt.Errorf("resilience: RateLimit needs Global bucket or KeyFunc")
	}
	if cfg.Global != nil {
		if err := cfg.Global.validate("global"); err != nil {
			return nil, err
		}
	}
	if cfg.KeyFunc != nil {
		if err := cfg.KeyLimit.validate("key"); err != nil {
			return nil, err
		}
	}
	if cfg.MaxKeys <= 0 {
		cfg.MaxKeys = defaultRateLimitMaxKeys
	}
	if cfg.RetryAfter <= 0 {
		cfg.RetryAfter = time.Second
	}

	rl := &rateLimiter{
		cfg:  cfg,
		lru:  list.New(),
		keys: make(map[string]*list.Element, 1024),
	}
	if cfg.Global != nil {
		rl.global = newTokenBucket(cfg.Global.Rate, cfg.Global.Burst, time.Now())
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !rl.allow(r, time.Now()) {
				writeRateLimited(w, cfg.RetryAfter, "rate limit exceeded")
				return
			}
			next.ServeHTTP(w, r)
		})
	}, nil
}

type rateLimiter struct {
	cfg    RateLimitConfig
	global *tokenBucket

	mu   sync.Mutex
	lru  *list.List               // 前端 = 最近使用；元素值为 *keyEntry
	keys map[string]*list.Element // key -> LRU 元素
}

type keyEntry struct {
	key    string
	bucket *tokenBucket
}

// allow 先判单 Key 桶再扣全局桶；任一拒绝即拒绝，防止单个恶意 Key 耗尽全局桶。
func (rl *rateLimiter) allow(r *http.Request, now time.Time) bool {
	if rl.cfg.KeyFunc != nil {
		if key, ok := rl.cfg.KeyFunc(r); ok && key != "" {
			if !rl.bucketFor(key, now).allow(now) {
				return false
			}
		}
	}
	if rl.global != nil && !rl.global.allow(now) {
		return false
	}
	return true
}

// bucketFor 返回 Key 对应的桶；桶表有界，超限逐出 LRU 尾端最久未用桶。
func (rl *rateLimiter) bucketFor(key string, now time.Time) *tokenBucket {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	if el, ok := rl.keys[key]; ok {
		rl.lru.MoveToFront(el)
		return el.Value.(*keyEntry).bucket
	}
	b := newTokenBucket(rl.cfg.KeyLimit.Rate, rl.cfg.KeyLimit.Burst, now)
	el := rl.lru.PushFront(&keyEntry{key: key, bucket: b})
	rl.keys[key] = el
	for rl.lru.Len() > rl.cfg.MaxKeys {
		tail := rl.lru.Back()
		if tail == nil {
			break
		}
		rl.lru.Remove(tail)
		delete(rl.keys, tail.Value.(*keyEntry).key)
	}
	return b
}

// Len 返回当前活跃 Key 桶数（诊断与测试用）。
func (rl *rateLimiter) Len() int {
	rl.mu.Lock()
	defer rl.mu.Unlock()
	return rl.lru.Len()
}
