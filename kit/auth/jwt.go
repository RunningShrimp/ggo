// Package auth 提供 gGo 显式策略鉴权的认证适配器（docs/design/02 §4）：
// JWT/OIDC Verifier（强制算法白名单、标准声明校验、JWKS 本地缓存 +
// singleflight 防击穿）与 API Key Verifier（恒时比较、前缀索引、双 Key
// 轮换）。实现 core.AuthVerifier 供 core.RequireAuth / RequirePerm 使用。
//
// 仅依赖 core 与标准库。
package auth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/hmac"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/RunningShrimp/ggo/core"
)

// ErrUnauthenticated 是认证失败哨兵；core 侧映射为 401。
var ErrUnauthenticated = errors.New("auth: unauthenticated")

// supportedAlgs 是允许的 JWT 签名算法白名单（docs/design/02 §4.2：
// 严禁 alg:none 与对称/非对称混用）。每个 Verifier 构造期显式声明子集。
var supportedAlgs = map[string]bool{
	"HS256": true, "RS256": true, "ES256": true,
}

// jwtClaims 是 RFC 7519 标准声明子集 + 自由扩展。
type jwtClaims struct {
	Sub   string         `json:"sub"`
	Iss   string         `json:"iss"`
	Aud   audience       `json:"aud"`
	Exp   int64          `json:"exp"`
	Nbf   int64          `json:"nbf"`
	Roles []string       `json:"-"`
	Perms []string       `json:"-"`
	Raw   map[string]any `json:"-"`
}

// audience 兼容字符串与数组两种 aud 形态。
type audience []string

func (a *audience) UnmarshalJSON(b []byte) error {
	var single string
	if err := json.Unmarshal(b, &single); err == nil {
		*a = audience{single}
		return nil
	}
	var multi []string
	if err := json.Unmarshal(b, &multi); err != nil {
		return fmt.Errorf("auth: aud must be string or array: %w", err)
	}
	*a = multi
	return nil
}

// JWTConfig 是 JWT Verifier 构造配置（构造期 Fail-Fast）。
type JWTConfig struct {
	// Algorithms 显式白名单（如 ["RS256","ES256"] 或 ["HS256"]）；
	// 空或含不支持算法即构造失败。
	Algorithms []string
	// HMACSecret 是 HS256 共享密钥（使用 HS256 时必填，>= 32 字节，RFC 7518 §3.2）。
	HMACSecret []byte
	// KeyProvider 非 nil 时为 RS256/ES256 提供 kid -> 公钥（PEM 静态表或 JWKS）。
	KeyProvider KeyProvider
	// Issuer 非 "" 时强制校验 iss。
	Issuer string
	// Audience 非 "" 时强制校验 aud 包含该值。
	Audience string
	// ClockSkew 是 exp/nbf 的允许时钟偏移上限（缺省 30s）。
	ClockSkew time.Duration
	// RoleClaim / PermClaim 是映射 Principal.Roles / Perms 的声明名
	//（缺省 "roles" 与 "perms"；perms 值支持数组或空格分隔字符串）。
	RoleClaim string
	PermClaim string
}

// KeyProvider 按 kid 返回非对称验证公钥。JWKSVerifier 实现此接口；
// 静态部署可用 StaticKeys。
type KeyProvider interface {
	Key(ctx context.Context, kid string) (any, error)
}

// JWTVerifier 实现 core.AuthVerifier：解析 Bearer JWT 并按白名单算法与
// 标准声明校验，映射 claims 至 core.Principal。
type JWTVerifier struct {
	cfg        JWTConfig
	algOK      map[string]bool
	rolesClaim string
	permsClaim string
}

// NewJWTVerifier 构造期校验算法白名单与密钥材料。
func NewJWTVerifier(opts ...JWTOption) (*JWTVerifier, error) {
	var cfg JWTConfig
	for _, o := range opts {
		o(&cfg)
	}
	if len(cfg.Algorithms) == 0 {
		return nil, fmt.Errorf("auth: JWTVerifier requires an explicit algorithm whitelist")
	}
	v := &JWTVerifier{
		cfg:        cfg,
		algOK:      make(map[string]bool, len(cfg.Algorithms)),
		rolesClaim: orDefault(cfg.RoleClaim, "roles"),
		permsClaim: orDefault(cfg.PermClaim, "perms"),
	}
	hasSym, hasAsym := false, false
	for _, a := range cfg.Algorithms {
		if !supportedAlgs[a] {
			return nil, fmt.Errorf("auth: algorithm %q is not supported (want HS256|RS256|ES256)", a)
		}
		v.algOK[a] = true
		if a == "HS256" {
			hasSym = true
		} else {
			hasAsym = true
		}
	}
	if hasSym && hasAsym {
		return nil, fmt.Errorf("auth: cannot mix symmetric (HS256) and asymmetric (RS256/ES256) algorithms")
	}
	if hasSym {
		if len(cfg.HMACSecret) < 32 {
			return nil, fmt.Errorf("auth: HS256 requires HMACSecret of >= 32 bytes, got %d", len(cfg.HMACSecret))
		}
	}
	if hasAsym && cfg.KeyProvider == nil {
		return nil, fmt.Errorf("auth: asymmetric algorithms require KeyProvider")
	}
	if cfg.ClockSkew <= 0 {
		cfg.ClockSkew = 30 * time.Second
	}
	v.cfg = cfg
	return v, nil
}

// Verify 实现 core.AuthVerifier（docs/design/02 §4.1）。
func (v *JWTVerifier) Verify(ctx context.Context, r *http.Request) (core.Principal, error) {
	token := bearerToken(r)
	if token == "" {
		return core.Principal{}, fmt.Errorf("%w: missing bearer token", ErrUnauthenticated)
	}
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return core.Principal{}, fmt.Errorf("%w: malformed JWT", ErrUnauthenticated)
	}
	headerRaw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return core.Principal{}, fmt.Errorf("%w: bad header encoding", ErrUnauthenticated)
	}
	var header struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(headerRaw, &header); err != nil {
		return core.Principal{}, fmt.Errorf("%w: bad header JSON", ErrUnauthenticated)
	}
	if !v.algOK[header.Alg] {
		return core.Principal{}, fmt.Errorf("%w: algorithm %q not allowed", ErrUnauthenticated, header.Alg)
	}

	signingInput := parts[0] + "." + parts[1]
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return core.Principal{}, fmt.Errorf("%w: bad signature encoding", ErrUnauthenticated)
	}
	if err := v.verifySignature(ctx, header.Alg, header.Kid, signingInput, sig); err != nil {
		return core.Principal{}, err
	}

	claimsRaw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return core.Principal{}, fmt.Errorf("%w: bad claims encoding", ErrUnauthenticated)
	}
	return v.principal(claimsRaw)
}

// verifySignature 按算法分派：HS256 恒时比较；RS256 PKCS1v15；ES256 r||s。
func (v *JWTVerifier) verifySignature(ctx context.Context, alg, kid, signingInput string, sig []byte) error {
	hash := sha256.Sum256([]byte(signingInput))
	switch alg {
	case "HS256":
		mac := hmac.New(sha256.New, v.cfg.HMACSecret)
		mac.Write([]byte(signingInput))
		want := mac.Sum(nil)
		if subtle.ConstantTimeCompare(sig, want) != 1 {
			return fmt.Errorf("%w: HMAC signature mismatch", ErrUnauthenticated)
		}
		return nil
	case "RS256":
		key, err := v.cfg.KeyProvider.Key(ctx, kid)
		if err != nil {
			return fmt.Errorf("%w: key lookup: %v", ErrUnauthenticated, err)
		}
		pub, ok := key.(*rsa.PublicKey)
		if !ok {
			return fmt.Errorf("%w: kid %q is not an RSA key", ErrUnauthenticated, kid)
		}
		if rsa.VerifyPKCS1v15(pub, crypto.SHA256, hash[:], sig) != nil {
			return fmt.Errorf("%w: RSA signature mismatch", ErrUnauthenticated)
		}
		return nil
	case "ES256":
		key, err := v.cfg.KeyProvider.Key(ctx, kid)
		if err != nil {
			return fmt.Errorf("%w: key lookup: %v", ErrUnauthenticated, err)
		}
		pub, ok := key.(*ecdsa.PublicKey)
		if !ok {
			return fmt.Errorf("%w: kid %q is not an EC key", ErrUnauthenticated, kid)
		}
		if len(sig) != 64 {
			return fmt.Errorf("%w: ES256 signature must be 64-byte r||s", ErrUnauthenticated)
		}
		r := new(big.Int).SetBytes(sig[:32])
		s := new(big.Int).SetBytes(sig[32:])
		if !ecdsa.Verify(pub, hash[:], r, s) {
			return fmt.Errorf("%w: ECDSA signature mismatch", ErrUnauthenticated)
		}
		return nil
	default:
		return fmt.Errorf("%w: algorithm %q not allowed", ErrUnauthenticated, alg)
	}
}

// principal 校验标准声明并映射 Principal（docs/design/02 §4.2：exp/nbf/iss/aud
// 与时钟偏移上限）。
func (v *JWTVerifier) principal(claimsRaw []byte) (core.Principal, error) {
	var claims jwtClaims
	if err := json.Unmarshal(claimsRaw, &claims); err != nil {
		return core.Principal{}, fmt.Errorf("%w: bad claims JSON", ErrUnauthenticated)
	}
	if err := json.Unmarshal(claimsRaw, &claims.Raw); err != nil {
		return core.Principal{}, fmt.Errorf("%w: bad claims JSON", ErrUnauthenticated)
	}
	now := time.Now()
	skew := v.cfg.ClockSkew
	if claims.Exp <= 0 {
		return core.Principal{}, fmt.Errorf("%w: missing or invalid exp claim", ErrUnauthenticated)
	}
	if now.After(time.Unix(claims.Exp, 0).Add(skew)) {
		return core.Principal{}, fmt.Errorf("%w: token expired", ErrUnauthenticated)
	}
	if claims.Nbf > 0 && now.Add(skew).Before(time.Unix(claims.Nbf, 0)) {
		return core.Principal{}, fmt.Errorf("%w: token not yet valid", ErrUnauthenticated)
	}
	if v.cfg.Issuer != "" && claims.Iss != v.cfg.Issuer {
		return core.Principal{}, fmt.Errorf("%w: unexpected issuer %q", ErrUnauthenticated, claims.Iss)
	}
	if v.cfg.Audience != "" && !contains(claims.Aud, v.cfg.Audience) {
		return core.Principal{}, fmt.Errorf("%w: audience mismatch", ErrUnauthenticated)
	}

	perms := make(map[string]struct{})
	for _, role := range stringList(claims.Raw[v.rolesClaim]) {
		claims.Roles = append(claims.Roles, role)
	}
	for _, perm := range stringList(claims.Raw[v.permsClaim]) {
		perms[perm] = struct{}{}
		claims.Perms = append(claims.Perms, perm)
	}
	return core.Principal{
		Subject: claims.Sub,
		Tenant:  tenantOf(claims.Raw),
		Roles:   claims.Roles,
		Perms:   perms,
		Claims:  claims.Raw,
	}, nil
}

// tenantOf 从常见租户声明（tid/tenant）提取租户标识。
func tenantOf(raw map[string]any) string {
	for _, k := range []string{"tid", "tenant", "tenant_id"} {
		if s, ok := raw[k].(string); ok && s != "" {
			return s
		}
	}
	return ""
}

// stringList 归一化数组或空格分隔字符串声明。
func stringList(v any) []string {
	switch t := v.(type) {
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
		return out
	case string:
		return strings.Fields(t)
	default:
		return nil
	}
}

// bearerToken 提取 Authorization: Bearer 头。
func bearerToken(r *http.Request) string {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) > len(prefix) && strings.EqualFold(h[:len(prefix)], prefix) {
		return strings.TrimSpace(h[len(prefix):])
	}
	return ""
}

func contains(list []string, want string) bool {
	for _, s := range list {
		if s == want {
			return true
		}
	}
	return false
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// StaticKeys 是内存 KeyProvider：静态 PEM/JWK 公钥表。
type StaticKeys map[string]any

// Key 实现 KeyProvider。
func (s StaticKeys) Key(ctx context.Context, kid string) (any, error) {
	if k, ok := s[kid]; ok {
		return k, nil
	}
	return nil, fmt.Errorf("auth: unknown kid %q", kid)
}
