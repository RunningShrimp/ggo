package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"net/http"
	"sort"
	"strings"

	"github.com/ggo-framework/ggo/core"
)

// APIKeyConfig 是 API Key Verifier 构造配置（docs/design/02 §4.2）。
//
// 密钥以 SHA-256 摘要形态配置（Users 配明文构造时立即哈希；Digests 直接
// 收摘要），验证时对请求头值哈希一次再恒时比较，避免明文常驻内存。
type APIKeyConfig struct {
	// Header 是密钥所在请求头（缺省 "X-API-Key"）。
	Header string
	// Users 是 (用户名, 明文密钥) 对；构造期哈希。
	Users [][2]string
	// Digests 是额外接受的小写 hex SHA-256 摘要（用于轮换期旧密钥）。
	Digests []string
}

// keyEntry 是单条可接受密钥：摘要 + 8 字符前缀索引。
type keyEntry struct {
	digest [32]byte
	sub    string
}

// APIKeyVerifier 实现 core.AuthVerifier：前缀索引 + SHA-256 + 恒时比较，
// 支持 Active/Previous 双密钥集轮换（docs/design/02 §4.2）。
type APIKeyVerifier struct {
	header   string
	byPrefix map[string][]keyEntry
}

// NewAPIKeyVerifier 构造期校验：至少一把密钥、摘要合法。
func NewAPIKeyVerifier(opts ...APIKeyOption) (*APIKeyVerifier, error) {
	var cfg APIKeyConfig
	for _, o := range opts {
		o(&cfg)
	}
	v := &APIKeyVerifier{
		header:   orDefault(cfg.Header, "X-API-Key"),
		byPrefix: make(map[string][]keyEntry),
	}
	add := func(plain []byte, sub string) {
		sum := sha256.Sum256(plain)
		v.add(sum, sub)
	}
	for _, pair := range cfg.Users {
		user, secret := pair[0], pair[1]
		if len(secret) < 16 {
			return nil, fmt.Errorf("auth: API key for user %q must be >= 16 bytes", user)
		}
		add([]byte(secret), user)
	}
	for _, d := range cfg.Digests {
		raw, err := hex.DecodeString(strings.ToLower(d))
		if err != nil || len(raw) != 32 {
			return nil, fmt.Errorf("auth: API key digest must be 64-char hex, got %q", d)
		}
		var sum [32]byte
		copy(sum[:], raw)
		v.add(sum, "")
	}
	if len(v.byPrefix) == 0 {
		return nil, fmt.Errorf("auth: APIKeyVerifier requires at least one key")
	}
	return v, nil
}

func (v *APIKeyVerifier) add(sum [32]byte, sub string) {
	prefix := hex.EncodeToString(sum[:4])
	v.byPrefix[prefix] = append(v.byPrefix[prefix], keyEntry{digest: sum, sub: sub})
}

// Verify 实现 core.AuthVerifier。
func (v *APIKeyVerifier) Verify(ctx context.Context, r *http.Request) (core.Principal, error) {
	presented := strings.TrimSpace(r.Header.Get(v.header))
	if presented == "" {
		return core.Principal{}, fmt.Errorf("%w: missing %s header", ErrUnauthenticated, v.header)
	}
	sum := sha256.Sum256([]byte(presented))
	prefix := hex.EncodeToString(sum[:4])

	candidates, ok := v.byPrefix[prefix]
	if !ok {
		return core.Principal{}, fmt.Errorf("%w: unknown API key", ErrUnauthenticated)
	}
	// 前缀索引可能碰撞：对候选逐一恒时比较。
	for _, entry := range candidates {
		if subtle.ConstantTimeCompare(sum[:], entry.digest[:]) == 1 {
			return core.Principal{
				Subject: entry.sub,
				Roles:   []string{"service"},
				Claims:  map[string]any{"auth": "api-key"},
			}, nil
		}
	}
	return core.Principal{}, fmt.Errorf("%w: unknown API key", ErrUnauthenticated)
}

// Keys 返回当前前缀索引（诊断用，按前缀排序）。
func (v *APIKeyVerifier) Keys() []string {
	out := make([]string, 0, len(v.byPrefix))
	for p := range v.byPrefix {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}
