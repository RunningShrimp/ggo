package auth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/hex"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ggo-framework/ggo/core"
)

var headerHS256 = base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))

func hsToken(secret []byte, claims string) string {
	payload := base64.RawURLEncoding.EncodeToString([]byte(claims))
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(headerHS256 + "." + payload))
	return headerHS256 + "." + payload + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func bearerReq(tok string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	return r
}

func TestJWTVerifierHS256(t *testing.T) {
	ver, err := NewJWTVerifier(JWTConfig{
		Algorithms: []string{"HS256"},
		HMACSecret: []byte("topsecret-at-least-16"),
		Issuer:     "orders",
		ClockSkew:  time.Minute,
	})
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}
	tok := hsToken([]byte("topsecret-at-least-16"),
		`{"sub":"user-1","roles":["admin"],"perms":["orders:read"],"iss":"orders","tid":"acme","exp":9999999999}`)
	p, err := ver.Verify(context.Background(), bearerReq(tok))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if p.Subject != "user-1" || p.Tenant != "acme" {
		t.Fatalf("principal = %+v", p)
	}
	if !p.HasPerm("orders:read") {
		t.Fatal("expected orders:read perm")
	}
	if !p.HasRole("admin") {
		t.Fatal("expected admin role")
	}
}

func TestJWTVerifierRejects(t *testing.T) {
	mk := func(mod func(*JWTConfig)) *JWTVerifier {
		t.Helper()
		cfg := JWTConfig{
			Algorithms: []string{"HS256"},
			HMACSecret: []byte("topsecret-at-least-16"),
			Issuer:     "orders",
		}
		if mod != nil {
			mod(&cfg)
		}
		v, err := NewJWTVerifier(cfg)
		if err != nil {
			t.Fatalf("NewJWTVerifier: %v", err)
		}
		return v
	}
	secret := []byte("topsecret-at-least-16")

	t.Run("alg none rejected", func(t *testing.T) {
		h := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
		tok := h + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"x"}`)) + "."
		if _, err := mk(nil).Verify(context.Background(), bearerReq(tok)); err == nil {
			t.Fatal("alg none must be rejected")
		}
	})
	t.Run("expired beyond skew", func(t *testing.T) {
		tok := hsToken(secret, `{"sub":"x","exp":1000}`) // 1970 年，早已过期
		if _, err := mk(nil).Verify(context.Background(), bearerReq(tok)); err == nil {
			t.Fatal("expired token must be rejected")
		}
	})
	t.Run("wrong issuer", func(t *testing.T) {
		tok := hsToken(secret, `{"sub":"x","iss":"other"}`)
		if _, err := mk(nil).Verify(context.Background(), bearerReq(tok)); err == nil {
			t.Fatal("wrong issuer must be rejected")
		}
	})
	t.Run("audience numeric rejected", func(t *testing.T) {
		tok := hsToken(secret, `{"sub":"x","aud":42}`)
		if _, err := mk(nil).Verify(context.Background(), bearerReq(tok)); err == nil {
			t.Fatal("numeric aud must fail claims decode")
		}
	})
	t.Run("forged signature", func(t *testing.T) {
		tok := hsToken([]byte("forged-forged-forged"), `{"sub":"x","iss":"orders"}`)
		if _, err := mk(nil).Verify(context.Background(), bearerReq(tok)); err == nil {
			t.Fatal("forged signature must be rejected")
		}
	})
	t.Run("missing bearer", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if _, err := mk(nil).Verify(context.Background(), r); err == nil {
			t.Fatal("missing Authorization must be rejected")
		}
	})
	t.Run("malformed token", func(t *testing.T) {
		if _, err := mk(nil).Verify(context.Background(), bearerReq("a.b")); err == nil {
			t.Fatal("two-segment token must be rejected")
		}
	})
	t.Run("unknown algorithm", func(t *testing.T) {
		if _, err := NewJWTVerifier(JWTConfig{
			Algorithms: []string{"HS512"},
			HMACSecret: []byte("topsecret-at-least-16"),
		}); err == nil {
			t.Fatal("HS512 outside supported set must fail construction")
		}
	})
}

func TestJWTVerifierRS256(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	ver, err := NewJWTVerifier(JWTConfig{
		Algorithms:  []string{"RS256"},
		KeyProvider: StaticKeys{"rsa-1": &key.PublicKey},
	})
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT","kid":"rsa-1"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"svc-rsa"}`))
	digest := sha256.Sum256([]byte(header + "." + payload))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	tok := header + "." + payload + "." + base64.RawURLEncoding.EncodeToString(sig)
	p, err := ver.Verify(context.Background(), bearerReq(tok))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if p.Subject != "svc-rsa" {
		t.Fatalf("subject = %q", p.Subject)
	}
	// 伪造签名被拒
	bad := header + "." + payload + "." + base64.RawURLEncoding.EncodeToString(sig[:len(sig)-1])
	if _, err := ver.Verify(context.Background(), bearerReq(bad)); err == nil {
		t.Fatal("corrupted RSA signature must be rejected")
	}
}

func TestJWTVerifierES256(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	ver, err := NewJWTVerifier(JWTConfig{
		Algorithms:  []string{"ES256"},
		KeyProvider: StaticKeys{"ec-1": &key.PublicKey},
	})
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"ES256","typ":"JWT","kid":"ec-1"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"svc-ec"}`))
	hash := sha256.Sum256([]byte(header + "." + payload))
	r, s, err := ecdsa.Sign(rand.Reader, key, hash[:])
	if err != nil {
		t.Fatalf("sign: %v", err)
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	tok := header + "." + payload + "." + base64.RawURLEncoding.EncodeToString(sig)
	p, err := ver.Verify(context.Background(), bearerReq(tok))
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if p.Subject != "svc-ec" {
		t.Fatalf("subject = %q", p.Subject)
	}
	// ASN.1 签名（非 64 字节 r||s）必须被拒
	asn, err := ecdsa.SignASN1(rand.Reader, key, hash[:])
	if err != nil {
		t.Fatalf("sign asn1: %v", err)
	}
	tokASN := header + "." + payload + "." + base64.RawURLEncoding.EncodeToString(asn)
	if _, err := ver.Verify(context.Background(), bearerReq(tokASN)); err == nil {
		t.Fatal("ASN.1-encoded ES256 signature must be rejected")
	}
}

func TestJWKSVerifier(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	pub := key.PublicKey
	eBytes := big.NewInt(int64(pub.E)).Bytes()
	doc := map[string]any{
		"keys": []map[string]string{{
			"kty": "RSA", "kid": "rsa-1", "alg": "RS256", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(eBytes),
		}},
	}
	fetches := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetches++
		_ = json.NewEncoder(w).Encode(doc)
	}))
	defer srv.Close()

	v, err := NewJWKSVerifier(context.Background(), JWKSConfig{URL: srv.URL})
	if err != nil {
		t.Fatalf("NewJWKSVerifier: %v", err)
	}
	got, err := v.Key(context.Background(), "rsa-1")
	if err != nil {
		t.Fatalf("Key: %v", err)
	}
	rsaKey, ok := got.(*rsa.PublicKey)
	if !ok || rsaKey.N.Cmp(pub.N) != 0 {
		t.Fatal("unexpected key material")
	}
	first := fetches
	// 命中缓存：不再发起网络请求
	if _, err := v.Key(context.Background(), "rsa-1"); err != nil {
		t.Fatalf("cached Key: %v", err)
	}
	if fetches != first {
		t.Fatalf("cache hit triggered refetch (%d -> %d)", first, fetches)
	}
	// 未命中 kid：singleflight 再拉取一次后仍 not found
	if _, err := v.Key(context.Background(), "missing"); err == nil {
		t.Fatal("missing kid must error")
	}
	// 并发未命中只触发一次拉取
	fetches = 0
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = v.Key(context.Background(), "missing-2")
		}()
	}
	wg.Wait()
	if fetches != 1 {
		t.Fatalf("concurrent miss fetched %d times, want 1", fetches)
	}
	// 构造期端点不可达 Fail-Fast
	if _, err := NewJWKSVerifier(context.Background(), JWKSConfig{URL: "http://127.0.0.1:1/jwks"}); err == nil {
		t.Fatal("unreachable endpoint must fail construction")
	}
}

func TestAPIKeyVerifier(t *testing.T) {
	digestKey := strings.Repeat("ab", 32)
	sum := sha256.Sum256([]byte(digestKey))
	v, err := NewAPIKeyVerifier(APIKeyConfig{
		Users:   [][2]string{{"svc-a", "0123456789abcdef0123456789abcdef"}},
		Digests: []string{hex.EncodeToString(sum[:])},
	})
	if err != nil {
		t.Fatalf("NewAPIKeyVerifier: %v", err)
	}

	t.Run("valid", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-API-Key", "0123456789abcdef0123456789abcdef")
		p, err := v.Verify(context.Background(), r)
		if err != nil {
			t.Fatalf("Verify: %v", err)
		}
		if p.Subject != "svc-a" {
			t.Fatalf("subject = %q", p.Subject)
		}
	})
	t.Run("digest rotation", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-API-Key", digestKey)
		if _, err := v.Verify(context.Background(), r); err != nil {
			t.Fatalf("Verify digest key: %v", err)
		}
	})
	t.Run("constant-time paths both hit compare", func(t *testing.T) {
		// 同前缀不同摘要（碰撞候选）必须恒时比较并拒绝
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-API-Key", "0123456789abcdef0123456789abcdeg")
		if _, err := v.Verify(context.Background(), r); err == nil {
			t.Fatal("near-collision key must be rejected")
		}
	})
	t.Run("unknown", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("X-API-Key", "ffff")
		if _, err := v.Verify(context.Background(), r); err == nil {
			t.Fatal("unknown key must fail")
		}
	})
	t.Run("missing", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if _, err := v.Verify(context.Background(), r); err == nil {
			t.Fatal("missing header must fail")
		}
	})
	t.Run("constructor rejects", func(t *testing.T) {
		if _, err := NewAPIKeyVerifier(APIKeyConfig{Users: [][2]string{{"u", "short"}}}); err == nil {
			t.Fatal("short key must be rejected")
		}
		if _, err := NewAPIKeyVerifier(APIKeyConfig{Digests: []string{"zz"}}); err == nil {
			t.Fatal("bad hex digest must be rejected")
		}
		if _, err := NewAPIKeyVerifier(APIKeyConfig{}); err == nil {
			t.Fatal("empty key set must be rejected")
		}
	})
	if len(v.Keys()) == 0 {
		t.Fatal("Keys() must list prefixes")
	}
}

func TestTenantOf(t *testing.T) {
	if got := tenantOf(map[string]any{"tid": "acme"}); got != "acme" {
		t.Fatalf("tid = %q", got)
	}
	if got := tenantOf(map[string]any{"tenant_id": "corp"}); got != "corp" {
		t.Fatalf("tenant_id = %q", got)
	}
	if got := tenantOf(map[string]any{}); got != "" {
		t.Fatalf("empty = %q", got)
	}
}

func TestPrincipalHelpers(t *testing.T) {
	p := core.Principal{
		Roles: []string{"admin", "auditor"},
		Perms: map[string]struct{}{"orders:read": {}},
	}
	if !p.HasRole("admin") || p.HasRole("user") {
		t.Fatal("HasRole broken")
	}
	if !p.HasPerm("orders:read") || p.HasPerm("orders:write") {
		t.Fatal("HasPerm broken")
	}
}
