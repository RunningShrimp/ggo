package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
)

func signTestJWT(t *testing.T, secret []byte, hdrJSON, claimsJSON string) string {
	t.Helper()
	h := base64.RawURLEncoding.EncodeToString([]byte(hdrJSON))
	p := base64.RawURLEncoding.EncodeToString([]byte(claimsJSON))
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(h + "." + p))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return h + "." + p + "." + sig
}

// setNonZeroPadBit flips an unused trailing base64url bit (still valid non-strict, invalid strict).
func setNonZeroPadBit(t *testing.T, s string) string {
	t.Helper()
	const alpha = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_"
	if len(s)%4 == 0 {
		t.Fatalf("base64url string %q has no padding bits to flip", s)
	}
	last := s[len(s)-1]
	idx := strings.IndexByte(alpha, last)
	if idx < 0 {
		t.Fatalf("invalid base64url char %q", last)
	}
	// len%4==2 has 4 unused low bits (mask 0x0f); len%4==3 has 2 unused low bits (mask 0x03).
	flipped := idx ^ 1
	return s[:len(s)-1] + string(alpha[flipped])
}

func verifyReq(t *testing.T, v contract.AuthVerifier, tok string) error {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	_, err := v.Verify(context.Background(), req)
	return err
}

func TestHS256VerifierHardening(t *testing.T) {
	secret := []byte("ruoyi-test-secret-32-bytes-long!")
	v, err := (&AuthService{secret: secret, issuer: "ruoyi-ggo", audience: "ruoyi-web"}).newJWTVerifier()
	if err != nil {
		t.Fatalf("newJWTVerifier: %v", err)
	}
	now := time.Now().Unix()

	validClaims := func(extra map[string]any) string {
		m := map[string]any{
			"sub":   "42",
			"uname": "alice",
			"roles": []string{"common"},
			"perms": []string{"system:user:list"},
			"iss":   "ruoyi-ggo",
			"aud":   "ruoyi-web",
			"exp":   now + 600,
		}
		for k, val := range extra {
			if val == nil {
				delete(m, k)
			} else {
				m[k] = val
			}
		}
		b, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	// Positive control.
	good := signTestJWT(t, secret, `{"alg":"HS256","typ":"JWT"}`, validClaims(map[string]any{"nbf": now - 10}))
	req := httptest.NewRequest(http.MethodGet, "/test", nil)
	req.Header.Set("Authorization", "Bearer "+good)
	p, err := v.Verify(context.Background(), req)
	if err != nil {
		t.Fatalf("expected valid token to pass, got %v", err)
	}
	if p.Subject != "42" || !p.HasRole("common") || !p.HasPerm("system:user:list") || p.Claims["uname"] != "alice" {
		t.Fatalf("unexpected principal: %+v", p)
	}

	// Secret < 32B must be rejected.
	if _, err := NewAuthService(WithSecret([]byte("short-secret-16b"))); err == nil {
		t.Fatal("expected NewAuthService to reject <32B secret")
	}
	if _, err := (&AuthService{secret: []byte("short-secret-16b")}).newJWTVerifier(); err == nil {
		t.Fatal("expected newJWTVerifier to reject <32B secret")
	}

	// Negative cases.
	parts := strings.Split(good, ".")
	// Ensure header/payload/sig have padding bits to corrupt (32B sig -> 43 chars, 43%4==3).
	badSigB64 := parts[0] + "." + parts[1] + "." + setNonZeroPadBit(t, parts[2])
	// Header `{"alg":"HS256","typ":"JWT"}` = 27 bytes (36 chars, %4==0); add space -> 28 -> 38 (%4==2).
	hdrNonCanonRaw := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"} `))
	hdrNonCanon := setNonZeroPadBit(t, hdrNonCanonRaw)
	macH := hmac.New(sha256.New, secret)
	macH.Write([]byte(hdrNonCanon + "." + parts[1]))
	badHdrB64 := hdrNonCanon + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(macH.Sum(nil))

	// Make payload length %3 != 0 for non-canonical base64 test.
	payRaw := validClaims(nil)
	for len(payRaw)%3 == 0 {
		payRaw += " "
	}
	payNonCanon := setNonZeroPadBit(t, base64.RawURLEncoding.EncodeToString([]byte(payRaw)))
	macP := hmac.New(sha256.New, secret)
	macP.Write([]byte(parts[0] + "." + payNonCanon))
	badPayB64 := parts[0] + "." + payNonCanon + "." + base64.RawURLEncoding.EncodeToString(macP.Sum(nil))

	cases := []struct {
		name string
		tok  string
	}{
		{"wrong alg RS256", signTestJWT(t, secret, `{"alg":"RS256","typ":"JWT"}`, validClaims(nil))},
		{"alg none", signTestJWT(t, secret, `{"alg":"none","typ":"JWT"}`, validClaims(nil))},
		{"missing exp", signTestJWT(t, secret, `{"alg":"HS256","typ":"JWT"}`, validClaims(map[string]any{"exp": nil}))},
		{"zero exp", signTestJWT(t, secret, `{"alg":"HS256","typ":"JWT"}`, validClaims(map[string]any{"exp": 0}))},
		{"expired exp", signTestJWT(t, secret, `{"alg":"HS256","typ":"JWT"}`, validClaims(map[string]any{"exp": now - 1}))},
		{"overflow exp 1e19", signTestJWT(t, secret, `{"alg":"HS256","typ":"JWT"}`, validClaims(map[string]any{"exp": 1e19}))},
		{"non-numeric exp", signTestJWT(t, secret, `{"alg":"HS256","typ":"JWT"}`, validClaims(map[string]any{"exp": "9999999999"}))},
		{"future nbf", signTestJWT(t, secret, `{"alg":"HS256","typ":"JWT"}`, validClaims(map[string]any{"nbf": now + 60}))},
		{"non-numeric nbf", signTestJWT(t, secret, `{"alg":"HS256","typ":"JWT"}`, validClaims(map[string]any{"nbf": "1"}))},
		{"overflow nbf 1e19", signTestJWT(t, secret, `{"alg":"HS256","typ":"JWT"}`, validClaims(map[string]any{"nbf": 1e19}))},
		{"bad signature", signTestJWT(t, []byte("other-secret-at-least-32-bytes!!"), `{"alg":"HS256","typ":"JWT"}`, validClaims(nil))},
		{"non-canonical header base64", badHdrB64},
		{"non-canonical payload base64", badPayB64},
		{"non-canonical sig base64", badSigB64},
		{"wrong iss", signTestJWT(t, secret, `{"alg":"HS256","typ":"JWT"}`, validClaims(map[string]any{"iss": "evil"}))},
		{"wrong aud", signTestJWT(t, secret, `{"alg":"HS256","typ":"JWT"}`, validClaims(map[string]any{"aud": "other"}))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := verifyReq(t, v, tc.tok); err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
		})
	}
}
