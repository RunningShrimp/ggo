package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"net/url"
	"sync"
	"time"
)

const (
	defaultRefreshCooldown = 30 * time.Second
	defaultJWKSTimeout     = 5 * time.Second
	maxNegCacheEntries     = 1024
)

var errUnsupportedJWK = errors.New("unsupported JWK")

// JWKSConfig 是 JWKSVerifier 构造配置（docs/design/02 §4.2：JWKS 本地缓存 +
// singleflight 防击穿 + 定时刷新）。
type JWKSConfig struct {
	// URL 是 JWKS 端点（默认强制 https，除非显式 AllowInsecureHTTP=true）。
	URL string
	// RefreshInterval 是后台刷新周期（缺省 0 = 不后台刷新，仅惰性刷新）。
	RefreshInterval time.Duration
	// RefreshCooldown 是未命中 kid 触发按需刷新的最小间隔（缺省 30s）。
	RefreshCooldown time.Duration
	// AllowInsecureHTTP 允许 http://（仅限本地测试，默认 false）。
	AllowInsecureHTTP bool
	// HTTPClient 可注入（缺省 5s 超时客户端；重定向始终禁用）。
	HTTPClient *http.Client
}

// jwksDocument 是 RFC 7517 JWKS 响应。
type jwksDocument struct {
	Keys []jwk `json:"keys"`
}

type jwk struct {
	Kty string `json:"kty"` // RSA | EC
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	Use string `json:"use"`
	N   string `json:"n"` // RSA modulus (base64url)
	E   string `json:"e"` // RSA exponent (base64url)
	Crv string `json:"crv"`
	X   string `json:"x"` // EC x (base64url)
	Y   string `json:"y"` // EC y (base64url)
}

// JWKSVerifier 实现 KeyProvider：拉取 JWKS、内存缓存、按 TTL/周期刷新，
// 并发未命中经单槽位 singleflight + 冷却 + 负缓存合并，防随机 kid 击穿。
type JWKSVerifier struct {
	cfg      JWKSConfig
	client   *http.Client
	cooldown time.Duration

	mu          sync.RWMutex
	keys        map[string]any
	negCache    map[string]time.Time
	negEarliest time.Time
	fetched     time.Time

	// 单槽位 singleflight：不按攻击者可控的 kid 建表，避免无界 map 与放大刷新。
	sfMu        sync.Mutex
	activeCall  *sfCall
	lastRefresh time.Time
	closed      bool

	stopCtx    context.Context
	stopCancel context.CancelFunc
	closeOnce  sync.Once
	wg         sync.WaitGroup
}

type sfCall struct {
	done chan struct{}
	err  error
}

// NewJWKSVerifier 构造并立即做一次拉取（构造期 Fail-Fast：端点不可达即报错）。
func NewJWKSVerifier(ctx context.Context, opts ...JWKSOption) (*JWKSVerifier, error) {
	var cfg JWKSConfig
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.URL == "" {
		return nil, fmt.Errorf("auth: JWKSVerifier requires URL")
	}
	u, err := url.Parse(cfg.URL)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("auth: JWKSVerifier invalid URL %q", cfg.URL)
	}
	if u.Scheme != "https" && !(cfg.AllowInsecureHTTP && u.Scheme == "http") {
		return nil, fmt.Errorf("auth: JWKSVerifier requires https URL, got %q", u.Scheme)
	}
	cooldown := cfg.RefreshCooldown
	if cooldown <= 0 {
		cooldown = defaultRefreshCooldown
	}
	var client http.Client
	if cfg.HTTPClient != nil {
		client = *cfg.HTTPClient
	} else {
		client = http.Client{Timeout: defaultJWKSTimeout}
	}
	if client.Timeout <= 0 {
		client.Timeout = defaultJWKSTimeout
	}
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return fmt.Errorf("auth: JWKS redirects are disabled")
	}
	stopCtx, stopCancel := context.WithCancel(context.WithoutCancel(ctx))
	v := &JWKSVerifier{
		cfg:        cfg,
		client:     &client,
		cooldown:   cooldown,
		keys:       make(map[string]any),
		negCache:   make(map[string]time.Time),
		stopCtx:    stopCtx,
		stopCancel: stopCancel,
	}
	initCtx, cancel := context.WithTimeout(ctx, v.requestTimeout())
	defer cancel()
	if err := v.refresh(initCtx); err != nil {
		stopCancel()
		return nil, fmt.Errorf("auth: initial JWKS fetch: %w", err)
	}
	if cfg.RefreshInterval > 0 {
		v.wg.Add(1)
		go v.refreshLoop()
	}
	return v, nil
}

// Close 停止后台刷新协程并取消进行中的刷新请求。可安全重复调用。
func (v *JWKSVerifier) Close() error {
	v.closeOnce.Do(func() {
		v.sfMu.Lock()
		v.closed = true
		v.sfMu.Unlock()
		v.stopCancel()
	})
	v.wg.Wait()
	return nil
}

func (v *JWKSVerifier) requestTimeout() time.Duration {
	if v.client != nil && v.client.Timeout > 0 {
		return v.client.Timeout
	}
	return defaultJWKSTimeout
}

// refreshLoop 周期刷新；刷新失败保留旧缓存（docs/design/02 §4.2）。
func (v *JWKSVerifier) refreshLoop() {
	defer v.wg.Done()
	t := time.NewTicker(v.cfg.RefreshInterval)
	defer t.Stop()
	for {
		select {
		case <-v.stopCtx.Done():
			return
		case <-t.C:
			ctx, cancel := context.WithTimeout(v.stopCtx, v.requestTimeout())
			_ = v.refresh(ctx) // 失败仅记录，不影响存量密钥
			cancel()
		}
	}
}

// refresh 拉取并替换密钥表；不支持的 JWK 类型（如 OKP/P-384/use:"enc"）跳过并告警，
// 已支持类型的非法密钥材料（如 <2048 位 RSA 或非法 EC 点）直接报错。
func (v *JWKSVerifier) refresh(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.cfg.URL, nil)
	if err != nil {
		return err
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("JWKS endpoint returned %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20)) // 1 MiB 上限防滥用
	if err != nil {
		return err
	}
	var doc jwksDocument
	if err := json.Unmarshal(body, &doc); err != nil {
		return fmt.Errorf("bad JWKS JSON: %w", err)
	}
	keys := make(map[string]any, len(doc.Keys))
	for _, k := range doc.Keys {
		pub, err := k.publicKey()
		if err != nil {
			if errors.Is(err, errUnsupportedJWK) {
				slog.Warn("auth: skipping unsupported JWK", "kid", k.Kid, "reason", err.Error())
				continue
			}
			return fmt.Errorf("kid %q: %w", k.Kid, err)
		}
		keys[k.Kid] = pub
	}
	v.mu.Lock()
	v.keys = keys
	v.fetched = time.Now()
	for kid := range keys {
		delete(v.negCache, kid)
	}
	if len(v.negCache) == 0 {
		v.negEarliest = time.Time{}
	}
	v.mu.Unlock()
	return nil
}

// Key 实现 KeyProvider；缓存未命中受负缓存、冷却与单槽位 singleflight 保护。
func (v *JWKSVerifier) Key(ctx context.Context, kid string) (any, error) {
	now := time.Now()
	v.mu.RLock()
	key, ok := v.keys[kid]
	negExp, negHit := v.negCache[kid]
	v.mu.RUnlock()
	if ok {
		return key, nil
	}
	if negHit && now.Before(negExp) {
		return nil, fmt.Errorf("auth: JWKS has no key for kid %q", kid)
	}

	call, err := v.beginFetch(kid, now)
	if err != nil {
		return nil, err
	}
	select {
	case <-call.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if call.err != nil {
		return nil, fmt.Errorf("auth: JWKS refresh for kid %q: %w", kid, call.err)
	}

	v.mu.RLock()
	key, ok = v.keys[kid]
	v.mu.RUnlock()
	if ok {
		return key, nil
	}
	v.recordNegative(kid, time.Now())
	return nil, fmt.Errorf("auth: JWKS has no key for kid %q", kid)
}

func (v *JWKSVerifier) recordNegative(kid string, now time.Time) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if _, exists := v.negCache[kid]; !exists && len(v.negCache) >= maxNegCacheEntries {
		if !v.negEarliest.IsZero() && now.Before(v.negEarliest) {
			return
		}
		var earliest time.Time
		for k, exp := range v.negCache {
			if !now.Before(exp) {
				delete(v.negCache, k)
				continue
			}
			if earliest.IsZero() || exp.Before(earliest) {
				earliest = exp
			}
		}
		v.negEarliest = earliest
		if len(v.negCache) >= maxNegCacheEntries {
			return
		}
	}
	exp := now.Add(v.cooldown)
	v.negCache[kid] = exp
	if v.negEarliest.IsZero() || exp.Before(v.negEarliest) {
		v.negEarliest = exp
	}
}

// beginFetch 返回当前进行中或新发起的单槽位 singleflight 刷新调用。
func (v *JWKSVerifier) beginFetch(kid string, now time.Time) (*sfCall, error) {
	v.sfMu.Lock()
	defer v.sfMu.Unlock()
	if v.activeCall != nil {
		return v.activeCall, nil
	}
	if v.closed {
		return nil, fmt.Errorf("auth: JWKSVerifier closed")
	}
	if !v.lastRefresh.IsZero() && now.Sub(v.lastRefresh) < v.cooldown {
		return nil, fmt.Errorf("auth: JWKS has no key for kid %q (refresh cooldown)", kid)
	}
	c := &sfCall{done: make(chan struct{})}
	v.activeCall = c
	v.lastRefresh = now
	v.wg.Add(1)
	go func() {
		defer func() {
			v.sfMu.Lock()
			v.activeCall = nil
			v.sfMu.Unlock()
			close(c.done)
			v.wg.Done()
		}()
		ctx, cancel := context.WithTimeout(v.stopCtx, v.requestTimeout())
		defer cancel()
		if err := v.refresh(ctx); err != nil {
			c.err = err
		}
	}()
	return c, nil
}

// publicKey 将 JWK 转为标准库公钥（RSA：n/e；EC：P-256 x/y）。
func (k *jwk) publicKey() (any, error) {
	if k.Use != "" && k.Use != "sig" {
		return nil, fmt.Errorf("%w: use %q", errUnsupportedJWK, k.Use)
	}
	switch k.Kty {
	case "RSA":
		nb, err := base64.RawURLEncoding.DecodeString(k.N)
		if err != nil {
			return nil, fmt.Errorf("bad modulus: %w", err)
		}
		eb, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil {
			return nil, fmt.Errorf("bad exponent: %w", err)
		}
		n := new(big.Int).SetBytes(nb)
		e := new(big.Int).SetBytes(eb)
		if n.BitLen() < 2048 || n.BitLen() > 16384 {
			return nil, fmt.Errorf("invalid RSA key size %d bits (want 2048..16384)", n.BitLen())
		}
		if !e.IsInt64() || e.Int64() < 3 || e.Int64()%2 == 0 || e.Int64() > 1<<31 {
			return nil, fmt.Errorf("implausible RSA exponent")
		}
		return &rsa.PublicKey{N: n, E: int(e.Int64())}, nil
	case "EC":
		if k.Crv != "P-256" {
			return nil, fmt.Errorf("%w: EC curve %q (want P-256)", errUnsupportedJWK, k.Crv)
		}
		xb, err := base64.RawURLEncoding.DecodeString(k.X)
		if err != nil {
			return nil, fmt.Errorf("bad x: %w", err)
		}
		yb, err := base64.RawURLEncoding.DecodeString(k.Y)
		if err != nil {
			return nil, fmt.Errorf("bad y: %w", err)
		}
		const coordLen = 32
		if len(xb) > coordLen || len(yb) > coordLen {
			return nil, fmt.Errorf("invalid EC P-256 coordinate length")
		}
		var sec1 [1 + 2*coordLen]byte
		sec1[0] = 0x04
		copy(sec1[1+coordLen-len(xb):1+coordLen], xb)
		copy(sec1[1+2*coordLen-len(yb):], yb)
		pub, err := ecdsa.ParseUncompressedPublicKey(elliptic.P256(), sec1[:])
		if err != nil {
			return nil, fmt.Errorf("invalid EC P-256 point: %w", err)
		}
		return pub, nil
	default:
		return nil, fmt.Errorf("%w: kty %q", errUnsupportedJWK, k.Kty)
	}
}
