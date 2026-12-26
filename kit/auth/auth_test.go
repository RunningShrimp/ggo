package auth

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core"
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
	secret := []byte("topsecret-at-least-32-bytes-long")
	ver, err := NewJWTVerifier(
		WithAlgorithms("HS256"),
		WithHMACSecret(secret),
		WithIssuer("orders"),
		WithClockSkew(time.Minute),
	)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}
	tok := hsToken(secret,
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
	secret := []byte("topsecret-at-least-32-bytes-long")
	mk := func(opts ...JWTOption) *JWTVerifier {
		t.Helper()
		opts = append([]JWTOption{
			WithAlgorithms("HS256"),
			WithHMACSecret(secret),
			WithIssuer("orders"),
		}, opts...)
		v, err := NewJWTVerifier(opts...)
		if err != nil {
			t.Fatalf("NewJWTVerifier: %v", err)
		}
		return v
	}

	t.Run("alg none rejected", func(t *testing.T) {
		h := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none","typ":"JWT"}`))
		tok := h + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"x"}`)) + "."
		if _, err := mk().Verify(context.Background(), bearerReq(tok)); err == nil {
			t.Fatal("alg none must be rejected")
		}
	})
	t.Run("expired beyond skew", func(t *testing.T) {
		tok := hsToken(secret, `{"sub":"x","exp":1000}`) // 1970 年，早已过期
		if _, err := mk().Verify(context.Background(), bearerReq(tok)); err == nil {
			t.Fatal("expired token must be rejected")
		}
	})
	t.Run("wrong issuer", func(t *testing.T) {
		tok := hsToken(secret, `{"sub":"x","iss":"other"}`)
		if _, err := mk().Verify(context.Background(), bearerReq(tok)); err == nil {
			t.Fatal("wrong issuer must be rejected")
		}
	})
	t.Run("audience numeric rejected", func(t *testing.T) {
		tok := hsToken(secret, `{"sub":"x","aud":42}`)
		if _, err := mk().Verify(context.Background(), bearerReq(tok)); err == nil {
			t.Fatal("numeric aud must fail claims decode")
		}
	})
	t.Run("forged signature", func(t *testing.T) {
		tok := hsToken([]byte("forged-forged-forged"), `{"sub":"x","iss":"orders"}`)
		if _, err := mk().Verify(context.Background(), bearerReq(tok)); err == nil {
			t.Fatal("forged signature must be rejected")
		}
	})
	t.Run("missing bearer", func(t *testing.T) {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if _, err := mk().Verify(context.Background(), r); err == nil {
			t.Fatal("missing Authorization must be rejected")
		}
	})
	t.Run("malformed token", func(t *testing.T) {
		if _, err := mk().Verify(context.Background(), bearerReq("a.b")); err == nil {
			t.Fatal("two-segment token must be rejected")
		}
	})
	t.Run("unknown algorithm", func(t *testing.T) {
		if _, err := NewJWTVerifier(
			WithAlgorithms("HS512"),
			WithHMACSecret(secret),
		); err == nil {
			t.Fatal("HS512 outside supported set must fail construction")
		}
	})
}

func TestJWTVerifierRS256(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("gen key: %v", err)
	}
	ver, err := NewJWTVerifier(
		WithAlgorithms("RS256"),
		WithKeyProvider(StaticKeys{"rsa-1": &key.PublicKey}),
	)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT","kid":"rsa-1"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"svc-rsa","exp":9999999999}`))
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
	ver, err := NewJWTVerifier(
		WithAlgorithms("ES256"),
		WithKeyProvider(StaticKeys{"ec-1": &key.PublicKey}),
	)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"ES256","typ":"JWT","kid":"ec-1"}`))
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"svc-ec","exp":9999999999}`))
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
	var fetches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetches.Add(1)
		_ = json.NewEncoder(w).Encode(doc)
	}))
	defer srv.Close()

	v, err := NewJWKSVerifier(context.Background(), WithURL(srv.URL), WithAllowInsecureHTTP(true))
	if err != nil {
		t.Fatalf("NewJWKSVerifier: %v", err)
	}
	defer func() { _ = v.Close() }()
	got, err := v.Key(context.Background(), "rsa-1")
	if err != nil {
		t.Fatalf("Key: %v", err)
	}
	rsaKey, ok := got.(*rsa.PublicKey)
	if !ok || rsaKey.N.Cmp(pub.N) != 0 {
		t.Fatal("unexpected key material")
	}
	first := fetches.Load()
	// 命中缓存：不再发起网络请求
	if _, err := v.Key(context.Background(), "rsa-1"); err != nil {
		t.Fatalf("cached Key: %v", err)
	}
	if fetches.Load() != first {
		t.Fatalf("cache hit triggered refetch (%d -> %d)", first, fetches.Load())
	}
	// 未命中 kid：singleflight 再拉取一次后仍 not found
	if _, err := v.Key(context.Background(), "missing"); err == nil {
		t.Fatal("missing kid must error")
	}
	// 并发未命中只触发一次拉取。用刷新后能命中的 kid：flight 完成后的迟到调用
	// 会命中缓存，计数不再依赖 8 个 goroutine 的相对调度。
	v.mu.Lock()
	v.keys = map[string]any{}
	v.mu.Unlock()
	v.sfMu.Lock()
	v.lastRefresh = time.Time{}
	v.sfMu.Unlock()
	fetches.Store(0)
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := v.Key(context.Background(), "rsa-1"); err != nil {
				t.Errorf("concurrent Key: %v", err)
			}
		}()
	}
	wg.Wait()
	if got := fetches.Load(); got != 1 {
		t.Fatalf("concurrent miss fetched %d times, want 1", got)
	}
	// 构造期端点不可达 Fail-Fast
	if _, err := NewJWKSVerifier(context.Background(), WithURL("http://127.0.0.1:1/jwks"), WithAllowInsecureHTTP(true)); err == nil {
		t.Fatal("unreachable endpoint must fail construction")
	}
}

func TestAPIKeyVerifier(t *testing.T) {
	digestKey := strings.Repeat("ab", 32)
	sum := sha256.Sum256([]byte(digestKey))
	v, err := NewAPIKeyVerifier(
		WithUsers([][2]string{{"svc-a", "0123456789abcdef0123456789abcdef"}}),
		WithDigests([]string{hex.EncodeToString(sum[:])}),
	)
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
		if _, err := NewAPIKeyVerifier(WithUsers([][2]string{{"u", "short"}})); err == nil {
			t.Fatal("short key must be rejected")
		}
		if _, err := NewAPIKeyVerifier(WithDigests([]string{"zz"})); err == nil {
			t.Fatal("bad hex digest must be rejected")
		}
		if _, err := NewAPIKeyVerifier(); err == nil {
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

func TestJWKSRejectsKidFloodAndCloses(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("gen rsa key: %v", err)
	}
	pub := rsaKey.PublicKey
	eBytes := big.NewInt(int64(pub.E)).Bytes()
	validRSA := map[string]string{
		"kty": "RSA", "kid": "rsa-ok", "alg": "RS256", "use": "sig",
		"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(eBytes),
	}
	okpKey := map[string]string{
		"kty": "OKP", "kid": "ed-1", "crv": "Ed25519", "x": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA",
	}
	encKey := map[string]string{
		"kty": "RSA", "kid": "enc-1", "use": "enc",
		"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(eBytes),
	}
	p384Key := map[string]string{
		"kty": "EC", "kid": "p384-1", "crv": "P-384",
		"x": "AAAA", "y": "AAAA",
	}
	doc := map[string]any{
		"keys": []map[string]string{okpKey, encKey, p384Key, validRSA},
	}

	var fetches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fetches.Add(1)
		_ = json.NewEncoder(w).Encode(doc)
	}))
	defer srv.Close()

	// Reject HTTP URL by default.
	if _, err := NewJWKSVerifier(context.Background(), WithURL(srv.URL)); err == nil {
		t.Fatal("HTTP JWKS URL must be rejected by default")
	}

	// Allow HTTP explicitly, skip OKP/enc/P-384 while keeping valid RSA key.
	v, err := NewJWKSVerifier(
		context.Background(),
		WithURL(srv.URL),
		WithAllowInsecureHTTP(true),
		WithRefreshInterval(50*time.Millisecond),
		WithRefreshCooldown(30*time.Second),
	)
	if err != nil {
		t.Fatalf("NewJWKSVerifier with mixed JWKS failed: %v", err)
	}
	if _, err := v.Key(context.Background(), "rsa-ok"); err != nil {
		t.Fatalf("valid RSA key must be available despite unsupported siblings: %v", err)
	}

	// 100 distinct unknown kids must trigger only 1 upstream refresh.
	// Reset refresh interval temporarily? Use a fresh verifier without background loop.
	_ = v.Close()

	fetches.Store(0)
	vFlood, err := NewJWKSVerifier(
		context.Background(),
		WithURL(srv.URL),
		WithAllowInsecureHTTP(true),
		WithRefreshCooldown(30*time.Second),
	)
	if err != nil {
		t.Fatalf("NewJWKSVerifier flood: %v", err)
	}
	defer func() { _ = vFlood.Close() }()
	beforeFlood := fetches.Load()
	for i := 0; i < 100; i++ {
		_, _ = vFlood.Key(context.Background(), fmt.Sprintf("random-kid-%d", i))
	}
	if got := fetches.Load() - beforeFlood; got != 1 {
		t.Fatalf("100 random kids triggered %d refreshes, want 1", got)
	}

	// Sending >maxNegCacheEntries distinct unknown kids during cooldown must neither
	// grow negCache past maxNegCacheEntries nor stall valid-token Key() lookups.
	for i := 0; i < maxNegCacheEntries+500; i++ {
		_, _ = vFlood.Key(context.Background(), fmt.Sprintf("flood-kid-%d", i))
	}
	if got := fetches.Load() - beforeFlood; got != 1 {
		t.Fatalf("cooldown flood triggered %d refreshes, want 1", got)
	}
	vFlood.mu.RLock()
	negLen := len(vFlood.negCache)
	vFlood.mu.RUnlock()
	if negLen > maxNegCacheEntries {
		t.Fatalf("negCache grew to %d, want <= %d", negLen, maxNegCacheEntries)
	}
	if _, err := vFlood.Key(context.Background(), "rsa-ok"); err != nil {
		t.Fatalf("valid key lookup failed during cooldown flood: %v", err)
	}

	// Also verify recordNegative caps size at maxNegCacheEntries and skips scan
	// before negEarliest, then evicts cleanly once expired.
	base := time.Now()
	for i := 0; i < maxNegCacheEntries+100; i++ {
		vFlood.recordNegative(fmt.Sprintf("cap-kid-%d", i), base)
	}
	vFlood.mu.RLock()
	capLen := len(vFlood.negCache)
	earliest := vFlood.negEarliest
	vFlood.mu.RUnlock()
	if capLen != maxNegCacheEntries {
		t.Fatalf("negCache len = %d, want %d", capLen, maxNegCacheEntries)
	}
	if earliest.IsZero() {
		t.Fatal("negEarliest must be tracked when negCache is populated")
	}
	// Advancing past expiry evicts expired entries and inserts the new kid.
	vFlood.recordNegative("after-expiry", base.Add(vFlood.cooldown+time.Second))
	vFlood.mu.RLock()
	_, okAfter := vFlood.negCache["after-expiry"]
	afterLen := len(vFlood.negCache)
	vFlood.mu.RUnlock()
	if !okAfter || afterLen != 1 {
		t.Fatalf("after expiry: ok=%v len=%d, want true/1", okAfter, afterLen)
	}

	// Close stops refreshLoop goroutine promptly.
	vClose, err := NewJWKSVerifier(
		context.Background(),
		WithURL(srv.URL),
		WithAllowInsecureHTTP(true),
		WithRefreshInterval(10*time.Millisecond),
	)
	if err != nil {
		t.Fatalf("NewJWKSVerifier close: %v", err)
	}
	if err := vClose.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := vClose.Close(); err != nil {
		t.Fatalf("idempotent Close: %v", err)
	}
	buf := make([]byte, 1<<20)
	stacks := string(buf[:runtime.Stack(buf, true)])
	if strings.Contains(stacks, "refreshLoop") {
		t.Fatalf("refreshLoop goroutine leaked after Close:\n%s", stacks)
	}

	// Off-curve EC P-256 point must be rejected.
	badECDoc := map[string]any{
		"keys": []map[string]string{{
			"kty": "EC", "kid": "bad-ec", "crv": "P-256",
			"x": base64.RawURLEncoding.EncodeToString(make([]byte, 32)),
			"y": base64.RawURLEncoding.EncodeToString(make([]byte, 32)),
		}},
	}
	badECSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(badECDoc)
	}))
	defer badECSrv.Close()
	if _, err := NewJWKSVerifier(context.Background(), WithURL(badECSrv.URL), WithAllowInsecureHTTP(true)); err == nil {
		t.Fatal("off-curve EC P-256 key must be rejected")
	}

	// Redirects must be rejected.
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL, http.StatusFound)
	}))
	defer redirSrv.Close()
	if _, err := NewJWKSVerifier(context.Background(), WithURL(redirSrv.URL), WithAllowInsecureHTTP(true)); err == nil {
		t.Fatal("JWKS redirect must be rejected")
	}

	// 512-bit RSA key must be rejected (construct modulus directly because Go 1.27+
	// rsa.GenerateKey refuses <1024-bit keys).
	weakMod := make([]byte, 64)
	weakMod[0] = 0x80
	weakMod[len(weakMod)-1] = 0x01
	weakDoc := map[string]any{
		"keys": []map[string]string{{
			"kty": "RSA", "kid": "weak-rsa", "alg": "RS256", "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(weakMod),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(65537).Bytes()),
		}},
	}
	weakSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(weakDoc)
	}))
	defer weakSrv.Close()
	if _, err := NewJWKSVerifier(context.Background(), WithURL(weakSrv.URL), WithAllowInsecureHTTP(true)); err == nil {
		t.Fatal("512-bit RSA key must be rejected")
	}
}

func TestJWTRequiresExpAndForbidsAlgMix(t *testing.T) {
	secret32 := []byte("0123456789abcdef0123456789abcdef")

	// Missing exp must be rejected.
	ver, err := NewJWTVerifier(
		WithAlgorithms("HS256"),
		WithHMACSecret(secret32),
	)
	if err != nil {
		t.Fatalf("NewJWTVerifier: %v", err)
	}
	noExp := hsToken(secret32, `{"sub":"user-1"}`)
	if _, err := ver.Verify(context.Background(), bearerReq(noExp)); err == nil {
		t.Fatal("token without exp must be rejected")
	}
	zeroExp := hsToken(secret32, `{"sub":"user-1","exp":0}`)
	if _, err := ver.Verify(context.Background(), bearerReq(zeroExp)); err == nil {
		t.Fatal("token with exp=0 must be rejected")
	}
	negExp := hsToken(secret32, `{"sub":"user-1","exp":-1}`)
	if _, err := ver.Verify(context.Background(), bearerReq(negExp)); err == nil {
		t.Fatal("token with negative exp must be rejected")
	}

	// Mixing symmetric (HS256) and asymmetric (RS256) must fail construction.
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("gen rsa key: %v", err)
	}
	if _, err := NewJWTVerifier(
		WithAlgorithms("HS256", "RS256"),
		WithHMACSecret(secret32),
		WithKeyProvider(StaticKeys{"rsa-1": &rsaKey.PublicKey}),
	); err == nil {
		t.Fatal("mixing HS256 and RS256 must fail construction")
	}

	// <32-byte HS256 secret must fail construction.
	if _, err := NewJWTVerifier(
		WithAlgorithms("HS256"),
		WithHMACSecret([]byte("short-secret-only-24-byt")),
	); err == nil {
		t.Fatal("HS256 secret shorter than 32 bytes must fail construction")
	}
}
