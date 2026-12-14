package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"sync"
	"time"
)

// JWKSConfig 是 JWKSVerifier 构造配置（docs/design/02 §4.2：JWKS 本地缓存 +
// singleflight 防击穿 + 定时刷新）。
type JWKSConfig struct {
	// URL 是 JWKS 端点（必须 https，测试可用 httptest server 的 http 地址）。
	URL string
	// RefreshInterval 是后台刷新周期（缺省 1h；0 = 不后台刷新，仅惰性刷新）。
	RefreshInterval time.Duration
	// HTTPClient 可注入（缺省 5s 超时客户端）。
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
// 并发首查经 singleflight 合并为一次网络请求。
type JWKSVerifier struct {
	cfg    JWKSConfig
	client *http.Client

	mu      sync.RWMutex
	keys    map[string]any
	fetched time.Time

	// singleflight：同一 kid 的并发 Key() 只发起一次网络拉取。
	sfMu sync.Mutex
	sf   map[string]*sfCall
}

type sfCall struct {
	done chan struct{}
	key  any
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
	v := &JWKSVerifier{
		cfg:    cfg,
		client: cfg.HTTPClient,
		keys:   make(map[string]any),
		sf:     make(map[string]*sfCall),
	}
	if v.client == nil {
		v.client = &http.Client{Timeout: 5 * time.Second}
	}
	if err := v.refresh(ctx); err != nil {
		return nil, fmt.Errorf("auth: initial JWKS fetch: %w", err)
	}
	if cfg.RefreshInterval > 0 {
		go v.refreshLoop()
	}
	return v, nil
}

// refreshLoop 周期刷新；刷新失败保留旧缓存（docs/design/02 §4.2）。
func (v *JWKSVerifier) refreshLoop() {
	t := time.NewTicker(v.cfg.RefreshInterval)
	defer t.Stop()
	for range t.C {
		ctx, cancel := context.WithTimeout(context.Background(), v.client.Timeout)
		_ = v.refresh(ctx) // 失败仅记录，不影响存量密钥
		cancel()
	}
}

// refresh 拉取并替换密钥表。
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
			return fmt.Errorf("kid %q: %w", k.Kid, err)
		}
		keys[k.Kid] = pub
	}
	v.mu.Lock()
	v.keys = keys
	v.fetched = time.Now()
	v.mu.Unlock()
	return nil
}

// Key 实现 KeyProvider；缓存未命中触发 singleflight 拉取。
func (v *JWKSVerifier) Key(ctx context.Context, kid string) (any, error) {
	v.mu.RLock()
	key, ok := v.keys[kid]
	v.mu.RUnlock()
	if ok {
		return key, nil
	}

	call := v.beginFetch(kid)
	select {
	case <-call.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return call.key, call.err
}

// beginFetch 返回该 kid 的进行中/新发起 singleflight 调用。
func (v *JWKSVerifier) beginFetch(kid string) *sfCall {
	v.sfMu.Lock()
	defer v.sfMu.Unlock()
	if c, ok := v.sf[kid]; ok {
		return c
	}
	c := &sfCall{done: make(chan struct{})}
	v.sf[kid] = c
	go func() {
		defer func() {
			v.sfMu.Lock()
			delete(v.sf, kid)
			v.sfMu.Unlock()
			close(c.done)
		}()
		if err := v.refresh(context.Background()); err != nil {
			c.err = fmt.Errorf("auth: JWKS refresh for kid %q: %w", kid, err)
			return
		}
		v.mu.RLock()
		c.key = v.keys[kid]
		v.mu.RUnlock()
		if c.key == nil {
			c.err = fmt.Errorf("auth: JWKS has no key for kid %q", kid)
		}
	}()
	return c
}

// publicKey 将 JWK 转为标准库公钥（RSA：n/e；EC：P-256 x/y）。
func (k *jwk) publicKey() (any, error) {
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
		if n.BitLen() < 512 || n.BitLen() > 16384 {
			return nil, fmt.Errorf("implausible RSA key material")
		}
		if !e.IsInt64() || e.Int64() <= 0 || e.Int64() > 1<<31 {
			return nil, fmt.Errorf("implausible RSA exponent")
		}
		return &rsa.PublicKey{N: n, E: int(e.Int64())}, nil
	case "EC":
		if k.Crv != "P-256" {
			return nil, fmt.Errorf("unsupported EC curve %q (want P-256)", k.Crv)
		}
		xb, err := base64.RawURLEncoding.DecodeString(k.X)
		if err != nil {
			return nil, fmt.Errorf("bad x: %w", err)
		}
		yb, err := base64.RawURLEncoding.DecodeString(k.Y)
		if err != nil {
			return nil, fmt.Errorf("bad y: %w", err)
		}
		x := new(big.Int).SetBytes(xb)
		y := new(big.Int).SetBytes(yb)
		return &ecdsa.PublicKey{Curve: elliptic.P256(), X: x, Y: y}, nil
	default:
		return nil, fmt.Errorf("unsupported kty %q", k.Kty)
	}
}
