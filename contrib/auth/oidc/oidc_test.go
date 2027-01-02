package oidc_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/contrib/auth/oidc"
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/golang-jwt/jwt/v5"
)

var (
	_ contract.AuthVerifier = (*oidc.Verifier)(nil)
	_ host.Component        = (*oidc.Verifier)(nil)
	_ host.Starter          = (*oidc.Verifier)(nil)
	_ host.Stopper          = (*oidc.Verifier)(nil)
)

func bearerReq(tok string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.Header.Set("Authorization", "Bearer "+tok)
	return r
}

func signToken(t *testing.T, method jwt.SigningMethod, kid string, key any, claims jwt.MapClaims) string {
	t.Helper()
	tok := jwt.NewWithClaims(method, claims)
	if kid != "" {
		tok.Header["kid"] = kid
	}
	s, err := tok.SignedString(key)
	if err != nil {
		t.Fatalf("sign %s: %v", method.Alg(), err)
	}
	return s
}

func b64u(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func rsaJWK(kid, alg, use string, pub *rsa.PublicKey) map[string]any {
	eb := make([]byte, 8)
	binary.BigEndian.PutUint64(eb, uint64(pub.E))
	for len(eb) > 1 && eb[0] == 0 {
		eb = eb[1:]
	}
	m := map[string]any{
		"kty": "RSA",
		"kid": kid,
		"n":   b64u(pub.N.Bytes()),
		"e":   b64u(eb),
	}
	if alg != "" {
		m["alg"] = alg
	}
	if use != "" {
		m["use"] = use
	}
	return m
}

func edJWK(kid, use string, pub ed25519.PublicKey) map[string]any {
	m := map[string]any{
		"kty": "OKP",
		"crv": "Ed25519",
		"kid": kid,
		"x":   b64u(pub),
	}
	if use != "" {
		m["use"] = use
	}
	return m
}

func ecJWK(kid, alg, crv string, pub *ecdsa.PublicKey) map[string]any {
	raw, err := pub.Bytes()
	if err != nil {
		panic(err)
	}
	size := (len(raw) - 1) / 2
	x := raw[1 : 1+size]
	y := raw[1+size:]
	return map[string]any{
		"kty": "EC",
		"crv": crv,
		"kid": kid,
		"alg": alg,
		"x":   b64u(x),
		"y":   b64u(y),
	}
}

func TestNewVerifier_SecurityRejections(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	weakRSA, err := rsa.GenerateKey(rand.Reader, 1024)
	if err != nil {
		t.Fatal(err)
	}
	secret := []byte("0123456789abcdef0123456789abcdef")

	if _, err := oidc.NewVerifier(nil); err == nil {
		t.Fatal("expected error for nil option")
	}
	if _, err := oidc.NewVerifier(oidc.WithHS256Secret([]byte("short"))); err == nil {
		t.Fatal("expected error for HS256 secret < 32 bytes")
	}
	if _, err := oidc.NewVerifier(
		oidc.WithHS256Secret(secret),
		oidc.WithStaticKey("r1", "RS256", &rsaKey.PublicKey),
	); err == nil {
		t.Fatal("expected error mixing symmetric and asymmetric algorithms")
	}
	if _, err := oidc.NewVerifier(
		oidc.WithHS256Secret(secret),
		oidc.WithJWKSURL("https://example.com/.well-known/jwks.json"),
	); err == nil {
		t.Fatal("expected error mixing HS256 and JWKS")
	}
	if _, err := oidc.NewVerifier(oidc.WithStaticKey("w1", "RS256", &weakRSA.PublicKey)); err == nil {
		t.Fatal("expected error for weak 1024-bit RSA key")
	}
	evenExp := &rsa.PublicKey{N: new(big.Int).Set(rsaKey.PublicKey.N), E: 4}
	if _, err := oidc.NewVerifier(oidc.WithStaticKey("e1", "RS256", evenExp)); err == nil {
		t.Fatal("expected error for even RSA exponent")
	}
	// Stage 0 carryover: even RSA modulus must be rejected.
	evenMod := new(big.Int).Set(rsaKey.PublicKey.N)
	evenMod.SetBit(evenMod, 0, 0)
	if _, err := oidc.NewVerifier(oidc.WithStaticKey("m1", "RS256", &rsa.PublicKey{N: evenMod, E: 65537})); err == nil {
		t.Fatal("expected error for even RSA modulus")
	}
	// HTTPS-only by default.
	if _, err := oidc.NewVerifier(
		oidc.WithJWKSURL("http://127.0.0.1:1234/jwks.json"),
		oidc.WithIssuer("https://iss.example"),
		oidc.WithAudience("my-api"),
	); err == nil {
		t.Fatal("expected error for HTTP JWKS URL without WithAllowInsecureHTTP(true)")
	}
	// No keys or JWKS URL.
	if _, err := oidc.NewVerifier(
		oidc.WithIssuer("https://issuer.example"),
		oidc.WithAudience("my-api"),
	); err == nil {
		t.Fatal("expected error with no key source configured")
	}
	// Mandatory Issuer and Audience unless explicitly skipped.
	if _, err := oidc.NewVerifier(
		oidc.WithHS256Secret(secret),
		oidc.WithAudience("my-api"),
	); err == nil {
		t.Fatal("expected error when issuer is omitted")
	}
	if _, err := oidc.NewVerifier(
		oidc.WithHS256Secret(secret),
		oidc.WithIssuer("https://iss.example"),
	); err == nil {
		t.Fatal("expected error when audience is omitted")
	}
	if _, err := oidc.NewVerifier(
		oidc.WithHS256Secret(secret),
		oidc.WithUnsafeSkipIssuerCheck(true),
		oidc.WithUnsafeSkipAudienceCheck(true),
	); err != nil {
		t.Fatalf("expected explicit unsafe skip options to succeed, got %v", err)
	}
}

func TestVerifier_AllAlgorithmsAndClaimsValidation(t *testing.T) {
	now := time.Now()
	secret := []byte("0123456789abcdef0123456789abcdef")

	// HS256
	hsV, err := oidc.NewVerifier(
		oidc.WithHS256Secret(secret),
		oidc.WithIssuer("https://iss.example"),
		oidc.WithAudience("my-api"),
	)
	if err != nil {
		t.Fatal(err)
	}
	goodClaims := func() jwt.MapClaims {
		return jwt.MapClaims{
			"sub":       "alice",
			"tenant_id": "t1",
			"roles":     []string{"admin"},
			"perms":     []string{"order:read"},
			"iss":       "https://iss.example",
			"aud":       []string{"my-api"},
			"nbf":       now.Add(-time.Minute).Unix(),
			"exp":       now.Add(time.Hour).Unix(),
		}
	}
	hsTok := signToken(t, jwt.SigningMethodHS256, "", secret, goodClaims())
	if p, err := hsV.Authenticate(t.Context(), contract.Credentials{Token: hsTok}); err != nil || p.Subject != "alice" {
		t.Fatalf("raw bearer: %v %v", p, err)
	}
	if _, err := hsV.Authenticate(t.Context(), contract.Credentials{Scheme: "basic", Token: hsTok}); err == nil {
		t.Fatal("wrong scheme accepted")
	}
	p, err := hsV.Verify(context.Background(), bearerReq(hsTok))
	if err != nil {
		t.Fatalf("HS256 verify: %v", err)
	}
	if p.Subject != "alice" || p.Tenant != "t1" || !p.HasRole("admin") || !p.HasPerm("order:read") {
		t.Fatalf("unexpected principal: %+v", p)
	}

	// Reject missing exp, exp=0, expired exp, future nbf, wrong iss, wrong aud, bad sub, and no token leak.
	badCases := []struct {
		name   string
		mutate func(jwt.MapClaims)
	}{
		{"missing exp", func(c jwt.MapClaims) { delete(c, "exp") }},
		{"zero exp", func(c jwt.MapClaims) { c["exp"] = 0 }},
		{"expired exp", func(c jwt.MapClaims) { c["exp"] = now.Add(-time.Hour).Unix() }},
		{"overflow exp 1e19", func(c jwt.MapClaims) { c["exp"] = 1e19 }},
		{"non-numeric exp", func(c jwt.MapClaims) { c["exp"] = "9999999999" }},
		{"future nbf", func(c jwt.MapClaims) { c["nbf"] = now.Add(time.Hour).Unix() }},
		{"overflow nbf 1e19", func(c jwt.MapClaims) { c["nbf"] = 1e19 }},
		{"non-numeric nbf", func(c jwt.MapClaims) { c["nbf"] = "1" }},
		{"wrong iss", func(c jwt.MapClaims) { c["iss"] = "https://evil.example" }},
		{"wrong aud", func(c jwt.MapClaims) { c["aud"] = []string{"other-api"} }},
		{"missing sub", func(c jwt.MapClaims) { delete(c, "sub") }},
		{"empty sub", func(c jwt.MapClaims) { c["sub"] = "   " }},
		{"numeric sub", func(c jwt.MapClaims) { c["sub"] = 42 }},
		{"array sub", func(c jwt.MapClaims) { c["sub"] = []string{"alice"} }},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			c := goodClaims()
			tc.mutate(c)
			tok := signToken(t, jwt.SigningMethodHS256, "", secret, c)
			_, err := hsV.Verify(context.Background(), bearerReq(tok))
			if err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
			if strings.Contains(err.Error(), tok) || strings.Contains(err.Error(), string(secret)) {
				t.Fatalf("error leaked token or secret: %v", err)
			}
		})
	}

	// Reject non-canonical base64url trailing padding bits in header, payload, and signature.
	flipPadBit := func(t *testing.T, s string) string {
		t.Helper()
		const alpha = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
		if len(s)%4 == 0 {
			t.Fatalf("base64url %q has no unused padding bits", s)
		}
		idx := strings.IndexByte(alpha, s[len(s)-1])
		return s[:len(s)-1] + string(alpha[idx^1])
	}
	parts := strings.Split(hsTok, ".")
	// Pad header JSON to 28 bytes (38 b64url chars, %4==2) so trailing unused bits exist.
	hdrRaw := b64u([]byte(`{"alg":"HS256","typ":"JWT"} `))
	hdrNonCanon := flipPadBit(t, hdrRaw)
	hdrTok := hdrNonCanon + "." + parts[1] + "." + parts[2]
	if _, err := hsV.Verify(context.Background(), bearerReq(hdrTok)); err == nil {
		t.Fatal("expected error for non-canonical header base64url padding bits")
	}
	payJSON, err := json.Marshal(goodClaims())
	if err != nil {
		t.Fatal(err)
	}
	for len(payJSON)%3 == 0 {
		payJSON = append(payJSON, ' ')
	}
	payTok := parts[0] + "." + flipPadBit(t, b64u(payJSON)) + "." + parts[2]
	if _, err := hsV.Verify(context.Background(), bearerReq(payTok)); err == nil {
		t.Fatal("expected error for non-canonical payload base64url padding bits")
	}
	sigTok := parts[0] + "." + parts[1] + "." + flipPadBit(t, parts[2])
	if _, err := hsV.Verify(context.Background(), bearerReq(sigTok)); err == nil {
		t.Fatal("expected error for non-canonical signature base64url padding bits")
	}

	// Asymmetric suite: RS256/384/512, PS256, ES256, ES384, EdDSA.
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	es256Key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	es384Key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edPub, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	asymV, err := oidc.NewVerifier(
		oidc.WithIssuer("https://iss.example"),
		oidc.WithAudience("my-api"),
		oidc.WithStaticKey("rs256", "RS256", &rsaKey.PublicKey),
		oidc.WithStaticKey("rs384", "RS384", &rsaKey.PublicKey),
		oidc.WithStaticKey("rs512", "RS512", &rsaKey.PublicKey),
		oidc.WithStaticKey("ps256", "PS256", &rsaKey.PublicKey),
		oidc.WithStaticKey("es256", "ES256", &es256Key.PublicKey),
		oidc.WithStaticKey("es384", "ES384", &es384Key.PublicKey),
		oidc.WithStaticKey("ed1", "EdDSA", edPub),
	)
	if err != nil {
		t.Fatalf("NewVerifier asym: %v", err)
	}
	suite := []struct {
		kid    string
		method jwt.SigningMethod
		priv   any
	}{
		{"rs256", jwt.SigningMethodRS256, rsaKey},
		{"rs384", jwt.SigningMethodRS384, rsaKey},
		{"rs512", jwt.SigningMethodRS512, rsaKey},
		{"ps256", jwt.SigningMethodPS256, rsaKey},
		{"es256", jwt.SigningMethodES256, es256Key},
		{"es384", jwt.SigningMethodES384, es384Key},
		{"ed1", jwt.SigningMethodEdDSA, edPriv},
	}
	for _, tc := range suite {
		t.Run(tc.method.Alg(), func(t *testing.T) {
			tok := signToken(t, tc.method, tc.kid, tc.priv, jwt.MapClaims{
				"sub": "bob",
				"iss": "https://iss.example",
				"aud": "my-api",
				"exp": now.Add(time.Hour).Unix(),
			})
			p, err := asymV.Verify(context.Background(), bearerReq(tok))
			if err != nil {
				t.Fatalf("%s verify failed: %v", tc.method.Alg(), err)
			}
			if p.Subject != "bob" {
				t.Fatalf("sub = %q, want bob", p.Subject)
			}
		})
	}

	// Reject HS256 token presented to asymmetric verifier (alg confusion).
	if _, err := asymV.Verify(context.Background(), bearerReq(hsTok)); err == nil {
		t.Fatal("expected error when HS256 token is presented to asymmetric verifier")
	}
	// Reject wrong alg for kid.
	wrongAlgTok := signToken(t, jwt.SigningMethodRS384, "rs256", rsaKey, jwt.MapClaims{
		"sub": "bob",
		"iss": "https://iss.example",
		"aud": "my-api",
		"exp": now.Add(time.Hour).Unix(),
	})
	if _, err := asymV.Verify(context.Background(), bearerReq(wrongAlgTok)); err == nil {
		t.Fatal("expected error when token alg mismatches key alg")
	}
}

func TestVerifier_JWKS_SkipsUnsupported_Singleflight_Cooldown_NegCache_Lifecycle(t *testing.T) {
	edPub, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecPub, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	evenMod := new(big.Int).Set(rsaKey.PublicKey.N)
	evenMod.SetBit(evenMod, 0, 0)

	var fetches atomic.Int32
	jwksBody, err := json.Marshal(map[string]any{
		"keys": []any{
			// Unsupported OKP curve -> must be skipped.
			map[string]any{"kty": "OKP", "crv": "X25519", "kid": "x25519", "x": b64u(make([]byte, 32))},
			// Encryption key -> must be skipped.
			edJWK("enc-key", "enc", edPub),
			// Even RSA modulus -> must be skipped.
			rsaJWK("even-rsa", "RS256", "sig", &rsa.PublicKey{N: evenMod, E: 65537}),
			// Valid keys!
			edJWK("good-ed", "sig", edPub),
			ecJWK("good-ec", "ES256", "P-256", &ecPub.PublicKey),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/jwks", http.StatusFound)
			return
		}
		fetches.Add(1)
		time.Sleep(30 * time.Millisecond)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(jwksBody)
	}))
	defer ts.Close()

	// Redirect must be blocked.
	redirV, err := oidc.NewVerifier(
		oidc.WithIssuer("https://iss.example"),
		oidc.WithAudience("my-api"),
		oidc.WithJWKSURL(ts.URL+"/redirect"),
		oidc.WithAllowInsecureHTTP(true),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := redirV.OnStart(context.Background()); err == nil {
		t.Fatal("expected error when JWKS endpoint redirects")
	}
	if fetches.Load() != 0 {
		t.Fatalf("redirect target must never be hit, fetches=%d", fetches.Load())
	}

	// Main JWKS verifier with short cooldown and bounded negative cache.
	v, err := oidc.NewVerifier(
		oidc.WithIssuer("https://iss.example"),
		oidc.WithAudience("my-api"),
		oidc.WithJWKSURL(ts.URL+"/jwks"),
		oidc.WithAllowInsecureHTTP(true),
		oidc.WithRefreshInterval(50*time.Millisecond),
		oidc.WithRefreshCooldown(200*time.Millisecond),
		oidc.WithNegCacheSize(4),
		oidc.WithNegCacheTTL(time.Minute),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.OnStart(context.Background()); err != nil {
		t.Fatalf("OnStart: %v", err)
	}
	if fetches.Load() != 1 {
		t.Fatalf("expected 1 initial fetch, got %d", fetches.Load())
	}

	// Valid EdDSA key works even though unsupported keys were alongside it.
	now := time.Now()
	edTok := signToken(t, jwt.SigningMethodEdDSA, "good-ed", edPriv, jwt.MapClaims{
		"sub": "carol",
		"iss": "https://iss.example",
		"aud": "my-api",
		"exp": now.Add(time.Hour).Unix(),
	})
	if p, err := v.Verify(context.Background(), bearerReq(edTok)); err != nil || p.Subject != "carol" {
		t.Fatalf("EdDSA via JWKS failed: p=%+v err=%v", p, err)
	}
	// Skipped enc key must fail verification.
	encTok := signToken(t, jwt.SigningMethodEdDSA, "enc-key", edPriv, jwt.MapClaims{
		"sub": "carol",
		"iss": "https://iss.example",
		"aud": "my-api",
		"exp": now.Add(time.Hour).Unix(),
	})
	if _, err := v.Verify(context.Background(), bearerReq(encTok)); err == nil {
		t.Fatal("expected enc key to be skipped")
	}

	// Stop background refresh so fetch counts are deterministic for singleflight/cooldown checks.
	if err := v.OnStop(context.Background()); err != nil {
		t.Fatalf("OnStop: %v", err)
	}
	// Idempotent stop.
	if err := v.OnStop(context.Background()); err != nil {
		t.Fatalf("second OnStop: %v", err)
	}
	afterStop := fetches.Load()
	time.Sleep(120 * time.Millisecond)
	if fetches.Load() != afterStop {
		t.Fatalf("background refresh continued after OnStop: before=%d after=%d", afterStop, fetches.Load())
	}

	// Singleflight + cooldown: test on a verifier before OnStop
	// (stopped verifiers must refuse new JWKS refreshes).
	sfV, err := oidc.NewVerifier(
		oidc.WithIssuer("https://iss.example"),
		oidc.WithAudience("my-api"),
		oidc.WithJWKSURL(ts.URL+"/jwks"),
		oidc.WithAllowInsecureHTTP(true),
		oidc.WithRefreshInterval(0),
		oidc.WithRefreshCooldown(200*time.Millisecond),
		oidc.WithNegCacheSize(4),
		oidc.WithNegCacheTTL(time.Minute),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := sfV.OnStart(context.Background()); err != nil {
		t.Fatalf("sfV OnStart: %v", err)
	}
	beforeSF := fetches.Load()
	unknownTok := signToken(t, jwt.SigningMethodEdDSA, "missing-kid-1", edPriv, jwt.MapClaims{
		"sub": "mallory",
		"iss": "https://iss.example",
		"aud": "my-api",
		"exp": now.Add(time.Hour).Unix(),
	})
	var wg sync.WaitGroup
	for range 10 {
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					t.Errorf("verify panic: %v", r)
				}
			}()
			_, _ = sfV.Verify(context.Background(), bearerReq(unknownTok))
		})
	}
	wg.Wait()
	if got := fetches.Load() - beforeSF; got != 1 {
		t.Fatalf("expected singleflight to coalesce 10 unknown-kid requests into 1 fetch, got %d", got)
	}

	// Negative cache + cooldown: subsequent unknown-kid hits cause 0 extra fetches.
	for _, kid := range []string{"missing-kid-1", "missing-kid-2", "missing-kid-3"} {
		tok := signToken(t, jwt.SigningMethodEdDSA, kid, edPriv, jwt.MapClaims{
			"sub": "mallory",
			"iss": "https://iss.example",
			"aud": "my-api",
			"exp": now.Add(time.Hour).Unix(),
		})
		if _, err := sfV.Verify(context.Background(), bearerReq(tok)); err == nil {
			t.Fatalf("expected error for unknown kid %s", kid)
		}
	}
	if got := fetches.Load() - beforeSF; got != 1 {
		t.Fatalf("expected cooldown/neg-cache to suppress extra fetches, got %d", got)
	}
	if err := sfV.OnStop(context.Background()); err != nil {
		t.Fatalf("sfV OnStop: %v", err)
	}
	// After OnStop, unknown-kid requests must not trigger any fetch.
	afterSFStop := fetches.Load()
	uncachedTok := signToken(t, jwt.SigningMethodEdDSA, "after-stop-kid", edPriv, jwt.MapClaims{
		"sub": "mallory",
		"iss": "https://iss.example",
		"aud": "my-api",
		"exp": now.Add(time.Hour).Unix(),
	})
	_, _ = sfV.Verify(context.Background(), bearerReq(uncachedTok))
	if fetches.Load() != afterSFStop {
		t.Fatalf("expected 0 fetches after OnStop, got %d", fetches.Load()-afterSFStop)
	}
}

func TestVerifier_CanceledCallerDoesNotAbortSingleflightFetch(t *testing.T) {
	edPub1, edPriv1, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	edPub2, edPriv2, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var serveNew atomic.Bool
	fetchStarted := make(chan struct{}, 4)
	releaseFetch := make(chan struct{})
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		var keys []any
		if serveNew.Load() {
			fetchStarted <- struct{}{}
			<-releaseFetch
			keys = []any{edJWK("k1", "sig", edPub1), edJWK("k2", "sig", edPub2)}
		} else {
			keys = []any{edJWK("k1", "sig", edPub1)}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"keys": keys})
	}))
	defer ts.Close()

	v, err := oidc.NewVerifier(
		oidc.WithIssuer("https://iss.example"),
		oidc.WithAudience("my-api"),
		oidc.WithJWKSURL(ts.URL),
		oidc.WithAllowInsecureHTTP(true),
		oidc.WithRefreshCooldown(40*time.Millisecond),
		oidc.WithHTTPTimeout(2*time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.OnStart(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.OnStop(context.Background()) })

	// Wait past initial OnStart cooldown so unknown kid triggers a singleflight refresh.
	time.Sleep(60 * time.Millisecond)
	serveNew.Store(true)
	closed := false
	defer func() {
		if !closed {
			close(releaseFetch)
		}
	}()
	tok2 := signToken(t, jwt.SigningMethodEdDSA, "k2", edPriv2, jwt.MapClaims{
		"sub": "dave",
		"iss": "https://iss.example",
		"aud": "my-api",
		"exp": time.Now().Add(time.Hour).Unix(),
	})

	// First caller cancels while fetch is in flight.
	ctx1, cancel1 := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				errCh <- fmt.Errorf("verify panic: %v", r)
			}
		}()
		_, err := v.Verify(ctx1, bearerReq(tok2))
		errCh <- err
	})
	select {
	case <-fetchStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for singleflight fetch to start")
	}
	cancel1()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected canceled caller to return context.Canceled, got %v", err)
	}
	wg.Wait()
	// Release fetch so detached singleflight completes and caches k2.
	closed = true
	close(releaseFetch)
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if p, err := v.Verify(context.Background(), bearerReq(tok2)); err == nil && p.Subject == "dave" {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Ensure k1 is still valid as well.
	tok1 := signToken(t, jwt.SigningMethodEdDSA, "k1", edPriv1, jwt.MapClaims{
		"sub": "alice", "iss": "https://iss.example", "aud": "my-api", "exp": time.Now().Add(time.Hour).Unix(),
	})
	_, err1 := v.Verify(context.Background(), bearerReq(tok1))
	t.Fatalf("detached singleflight failed to populate k2 (k1 err=%v)", err1)
}

func TestVerifier_StaticKeyPreservedAndEmptyJWKSRetainsCache(t *testing.T) {
	staticPub, staticPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	remotePub, remotePriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	spoofPub, spoofPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	var mode atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch mode.Load() {
		case 0:
			// Includes remote key AND attempts to shadow static kid.
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{
				edJWK("remote-1", "sig", remotePub),
				edJWK("static-1", "sig", spoofPub),
			}})
		case 1:
			// Empty key set.
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{}})
		case 2:
			// All unsupported keys.
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{
				map[string]any{"kty": "OKP", "crv": "X25519", "kid": "x1", "x": b64u(make([]byte, 32))},
			}})
		}
	}))
	defer ts.Close()

	v, err := oidc.NewVerifier(
		oidc.WithIssuer("https://iss.example"),
		oidc.WithAudience("my-api"),
		oidc.WithStaticKey("static-1", "EdDSA", staticPub),
		oidc.WithJWKSURL(ts.URL),
		oidc.WithAllowInsecureHTTP(true),
		oidc.WithRefreshInterval(30*time.Millisecond),
	)
	if err != nil {
		t.Fatal(err)
	}
	if err := v.OnStart(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.OnStop(context.Background()) })

	exp := time.Now().Add(time.Hour).Unix()
	staticTok := signToken(t, jwt.SigningMethodEdDSA, "static-1", staticPriv, jwt.MapClaims{
		"sub": "s", "iss": "https://iss.example", "aud": "my-api", "exp": exp,
	})
	spoofTok := signToken(t, jwt.SigningMethodEdDSA, "static-1", spoofPriv, jwt.MapClaims{
		"sub": "bad", "iss": "https://iss.example", "aud": "my-api", "exp": exp,
	})
	remoteTok := signToken(t, jwt.SigningMethodEdDSA, "remote-1", remotePriv, jwt.MapClaims{
		"sub": "r", "iss": "https://iss.example", "aud": "my-api", "exp": exp,
	})

	// Static key preserved and not overridden by remote JWKS.
	if _, err := v.Verify(context.Background(), bearerReq(staticTok)); err != nil {
		t.Fatalf("static key lost after JWKS refresh: %v", err)
	}
	if _, err := v.Verify(context.Background(), bearerReq(spoofTok)); err == nil {
		t.Fatal("remote JWKS must not override static key with same kid")
	}
	if _, err := v.Verify(context.Background(), bearerReq(remoteTok)); err != nil {
		t.Fatalf("remote key missing after JWKS refresh: %v", err)
	}

	// Empty and all-skipped JWKS refreshes must retain last-good cached keys.
	for _, m := range []int32{1, 2} {
		mode.Store(m)
		time.Sleep(80 * time.Millisecond)
		if _, err := v.Verify(context.Background(), bearerReq(remoteTok)); err != nil {
			t.Fatalf("mode %d wiped last-good remote key: %v", m, err)
		}
		if _, err := v.Verify(context.Background(), bearerReq(staticTok)); err != nil {
			t.Fatalf("mode %d wiped static key: %v", m, err)
		}
	}
}

func TestExtraOptionsNameAndLeeway(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	v, err := oidc.NewVerifier(
		oidc.WithName("custom-oidc"),
		oidc.WithIssuer("https://iss.example"),
		oidc.WithAudience("my-api"),
		oidc.WithLeeway(5*time.Second),
		oidc.WithStaticKey("kid-1", "EdDSA", pub),
	)
	if err != nil {
		t.Fatalf("NewVerifier: %v", err)
	}
	if v.Name() != "custom-oidc" {
		t.Fatalf("Name() = %q, want custom-oidc", v.Name())
	}
}

func TestHardeningNonStringKidKeylessOversizedRSABoundsAndMaxToken(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	edPub, edPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	// Reject RSA modulus > 8192 bits and exponent > (1<<31)-1.
	hugeN := new(big.Int).Lsh(big.NewInt(1), 8193)
	hugeN.SetBit(hugeN, 0, 1)
	if _, err := oidc.NewVerifier(oidc.WithStaticKey("big", "RS256", &rsa.PublicKey{N: hugeN, E: 65537})); err == nil {
		t.Fatal("expected >8192-bit RSA modulus rejected")
	}
	if _, err := oidc.NewVerifier(oidc.WithStaticKey("bige", "RS256", &rsa.PublicKey{N: rsaKey.PublicKey.N, E: int(uint64(1)<<31) + 1})); err == nil {
		t.Fatal("expected RSA exponent > (1<<31)-1 rejected")
	}

	// Non-string present kid must be rejected even if keyless key matches alg.
	v, err := oidc.NewVerifier(
		oidc.WithIssuer("https://iss.example"),
		oidc.WithAudience("my-api"),
		oidc.WithStaticKey("", "EdDSA", edPub),
		oidc.WithStaticKey("rsa-1", "RS256", &rsaKey.PublicKey),
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, badKid := range []any{123, nil, []string{"k"}, true} {
		tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{
			"sub": "alice",
			"iss": "https://iss.example",
			"aud": "my-api",
			"exp": time.Now().Add(time.Hour).Unix(),
		})
		tok.Header["kid"] = badKid
		signed, err := tok.SignedString(edPriv)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := v.Verify(t.Context(), bearerReq(signed)); err == nil {
			t.Fatalf("expected non-string kid %#v rejected", badKid)
		}
	}

	// Explicit keyless entry v.keys[""] (EdDSA) must NOT fall back to "rsa-1" for un-kidded RS256 token.
	unKiddedRSA := signToken(t, jwt.SigningMethodRS256, "", rsaKey, jwt.MapClaims{
		"sub": "alice",
		"iss": "https://iss.example",
		"aud": "my-api",
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	if _, err := v.Verify(t.Context(), bearerReq(unKiddedRSA)); err == nil {
		t.Fatal("expected explicit keyless mismatch not to fall back to keyed rsa-1")
	}

	// Valid un-kidded EdDSA token matches explicit v.keys[""].
	unKiddedEd := signToken(t, jwt.SigningMethodEdDSA, "", edPriv, jwt.MapClaims{
		"sub": "alice",
		"iss": "https://iss.example",
		"aud": "my-api",
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	if p, err := v.Verify(t.Context(), bearerReq(unKiddedEd)); err != nil || p.Subject != "alice" {
		t.Fatalf("expected explicit keyless EdDSA match, got p=%+v err=%v", p, err)
	}

	// Raw JWT exceeding 16 KiB must be rejected before base64 decoding.
	bigTok := signToken(t, jwt.SigningMethodEdDSA, "", edPriv, jwt.MapClaims{
		"sub": "alice",
		"iss": "https://iss.example",
		"aud": "my-api",
		"pad": strings.Repeat("x", 17<<10),
		"exp": time.Now().Add(time.Hour).Unix(),
	})
	if _, err := v.Verify(t.Context(), bearerReq(bigTok)); err == nil {
		t.Fatal("expected oversized JWT (>16 KiB) rejected")
	}

	// Canceled context must fail fast in OnStart and Authenticate.
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if err := v.OnStart(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected OnStart context.Canceled, got %v", err)
	}
	if _, err := v.Authenticate(canceled, contract.Credentials{Token: unKiddedEd}); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected Authenticate context.Canceled, got %v", err)
	}
}

func TestCustomClaimsMapperRejectsEmptySubject(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	v, err := oidc.NewVerifier(
		oidc.WithHS256Secret(secret),
		oidc.WithIssuer("https://iss.example"),
		oidc.WithAudience("my-api"),
		oidc.WithClaimsMapper(func(jwt.MapClaims) (contract.Principal, error) {
			return contract.Principal{Subject: "   "}, nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	tok := signToken(t, jwt.SigningMethodHS256, "", secret, jwt.MapClaims{
		"sub": "alice", "iss": "https://iss.example", "aud": "my-api", "exp": time.Now().Add(time.Hour).Unix(),
	})
	if _, err := v.Verify(t.Context(), bearerReq(tok)); err == nil {
		t.Fatal("expected empty subject from custom mapper rejected")
	}
}

func TestJWKSOutageReturnsUnavailableAndCustomHTTPClient(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{"keys": []any{edJWK("k1", "sig", pub)}})
	if err != nil {
		t.Fatal(err)
	}
	var fail atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if fail.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	defer ts.Close()

	// Custom HTTP client with zero Timeout must fall back to httpTimeout instead of expiring immediately.
	customClient := &http.Client{Transport: ts.Client().Transport}
	v, err := oidc.NewVerifier(
		oidc.WithIssuer("https://iss.example"),
		oidc.WithAudience("my-api"),
		oidc.WithJWKSURL(ts.URL),
		oidc.WithAllowInsecureHTTP(true),
		oidc.WithHTTPClient(customClient),
		oidc.WithRefreshCooldown(0),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = v.OnStop(context.Background()) })

	fail.Store(true)
	tok := signToken(t, jwt.SigningMethodEdDSA, "missing-kid", priv, jwt.MapClaims{
		"sub": "alice", "iss": "https://iss.example", "aud": "my-api", "exp": time.Now().Add(time.Hour).Unix(),
	})
	_, err = v.Verify(t.Context(), bearerReq(tok))
	ce, ok := errors.AsType[*contract.Error](err)
	if !ok || ce.Kind() != contract.KindUnavailable {
		t.Fatalf("expected KindUnavailable on JWKS 503 outage, got %v", err)
	}
	if _, err := oidc.NewVerifier(
		oidc.WithIssuer("https://iss.example"),
		oidc.WithAudience("my-api"),
		oidc.WithJWKSURL(ts.URL),
		oidc.WithHTTPClient(nil),
	); err == nil {
		t.Fatal("expected nil WithHTTPClient rejected")
	}
}
