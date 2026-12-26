package auth

import (
	"net/http"
	"time"
)

// APIKeyOption 定制 APIKeyConfig（functional options 形态，V-1 迁移）。
type APIKeyOption func(*APIKeyConfig)

// WithHeader 设置密钥请求头名。
func WithHeader(name string) APIKeyOption { return func(c *APIKeyConfig) { c.Header = name } }

// WithUsers 设置 (用户名, 明文密钥) 对。
func WithUsers(users [][2]string) APIKeyOption { return func(c *APIKeyConfig) { c.Users = users } }

// WithDigests 设置额外接受的 SHA-256 摘要。
func WithDigests(digests []string) APIKeyOption { return func(c *APIKeyConfig) { c.Digests = digests } }

// JWTOption 定制 JWTConfig。
type JWTOption func(*JWTConfig)

// WithAlgorithms 设置算法白名单。
func WithAlgorithms(algs ...string) JWTOption { return func(c *JWTConfig) { c.Algorithms = algs } }

// WithHMACSecret 设置 HS256 共享密钥。
func WithHMACSecret(secret []byte) JWTOption { return func(c *JWTConfig) { c.HMACSecret = secret } }

// WithKeyProvider 设置非对称算法公钥源。
func WithKeyProvider(p KeyProvider) JWTOption { return func(c *JWTConfig) { c.KeyProvider = p } }

// WithIssuer 设置强制校验的 iss。
func WithIssuer(issuer string) JWTOption { return func(c *JWTConfig) { c.Issuer = issuer } }

// WithAudience 设置强制校验的 aud。
func WithAudience(audience string) JWTOption { return func(c *JWTConfig) { c.Audience = audience } }

// WithClockSkew 设置时钟偏移上限。
func WithClockSkew(d time.Duration) JWTOption { return func(c *JWTConfig) { c.ClockSkew = d } }

// WithRoleClaim 设置角色声明名。
func WithRoleClaim(claim string) JWTOption { return func(c *JWTConfig) { c.RoleClaim = claim } }

// WithPermClaim 设置权限声明名。
func WithPermClaim(claim string) JWTOption { return func(c *JWTConfig) { c.PermClaim = claim } }

// JWKSOption 定制 JWKSConfig。
type JWKSOption func(*JWKSConfig)

// WithURL 设置 JWKS 端点。
func WithURL(url string) JWKSOption { return func(c *JWKSConfig) { c.URL = url } }

// WithRefreshInterval 设置后台刷新周期。
func WithRefreshInterval(d time.Duration) JWKSOption {
	return func(c *JWKSConfig) { c.RefreshInterval = d }
}

// WithHTTPClient 注入自定义 HTTP 客户端。
func WithHTTPClient(client *http.Client) JWKSOption {
	return func(c *JWKSConfig) { c.HTTPClient = client }
}

// WithAllowInsecureHTTP 允许 http:// JWKS 端点（仅限本地测试；默认 false，强制 https://）。
func WithAllowInsecureHTTP(allow bool) JWKSOption {
	return func(c *JWKSConfig) { c.AllowInsecureHTTP = allow }
}

// WithRefreshCooldown 设置未命中 kid 触发按需刷新的最小冷却间隔（缺省 30s）。
func WithRefreshCooldown(d time.Duration) JWKSOption {
	return func(c *JWKSConfig) { c.RefreshCooldown = d }
}
