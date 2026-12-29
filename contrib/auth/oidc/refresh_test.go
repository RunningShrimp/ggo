package oidc

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/golang-jwt/jwt/v5"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestRefreshPanicReleasesSingleflight(t *testing.T) {
	v, err := NewVerifier(WithJWKSURL("https://example.invalid/keys"))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	v.httpClient.Transport = transportFunc(func(*http.Request) (*http.Response, error) {
		calls++
		panic("transport failure")
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	for range 2 {
		if err := v.OnStart(ctx); err == nil || !strings.Contains(err.Error(), "panic") {
			t.Fatalf("refresh panic was not reported: %v", err)
		}
	}
	if calls != 2 {
		t.Fatalf("fetch count %d", calls)
	}
	if err := v.OnStop(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestStopJoinsDetachedRefresh(t *testing.T) {
	v, err := NewVerifier(WithJWKSURL("https://example.invalid/keys"))
	if err != nil {
		t.Fatal(err)
	}
	started, done := make(chan struct{}), make(chan struct{})
	v.httpClient.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		close(started)
		<-r.Context().Done()
		close(done)
		return nil, r.Context().Err()
	})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := v.refreshJWKS(ctx, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("refresh: %v", err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("no shared fetch started")
	}
	stopCtx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	if err := v.OnStop(stopCtx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	default:
		t.Error("OnStop returned before detached fetch finished")
	}
}

func makeRSAMap(t *testing.T, kid string, pub *rsa.PublicKey) map[string]any {
	t.Helper()
	eb := make([]byte, 8)
	binary.BigEndian.PutUint64(eb, uint64(pub.E))
	for len(eb) > 1 && eb[0] == 0 {
		eb = eb[1:]
	}
	return map[string]any{
		"kty": "RSA",
		"kid": kid,
		"alg": "RS256",
		"n":   base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e":   base64.RawURLEncoding.EncodeToString(eb),
	}
}

func TestOnStartAfterOnStopDoesNotSpawnRefresh(t *testing.T) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{"keys": []any{makeRSAMap(t, "k1", &k.PublicKey)}})
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewVerifier(WithJWKSURL("https://example.invalid/keys"), WithRefreshInterval(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	v.httpClient.Transport = transportFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(body))), Header: http.Header{}}, nil
	})
	if err := v.OnStop(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := v.OnStart(t.Context()); err == nil {
		t.Fatal("expected OnStart after OnStop to fail")
	}
	v.lifeMu.Lock()
	c := v.cancel
	v.lifeMu.Unlock()
	if c != nil {
		t.Fatal("periodic refresh goroutine spawned after OnStop")
	}
}

func TestFetchJWKSRejectsDuplicateKidAndMultipleKeyless(t *testing.T) {
	k1, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	k2, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		keys []any
	}{
		{"duplicate kid", []any{makeRSAMap(t, "dup", &k1.PublicKey), makeRSAMap(t, "dup", &k2.PublicKey)}},
		{"multiple keyless", []any{makeRSAMap(t, "", &k1.PublicKey), makeRSAMap(t, "", &k2.PublicKey)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(map[string]any{"keys": tc.keys})
			if err != nil {
				t.Fatal(err)
			}
			v, err := NewVerifier(WithJWKSURL("https://example.invalid/keys"))
			if err != nil {
				t.Fatal(err)
			}
			v.httpClient.Transport = transportFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(raw))), Header: http.Header{}}, nil
			})
			if _, err := v.fetchJWKS(t.Context()); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestUnknownKidCooldownDoesNotStarveScheduledRefreshAndSanitizesURLError(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	jwksBody, err := json.Marshal(map[string]any{
		"keys": []any{map[string]any{
			"kty": "OKP", "crv": "Ed25519", "kid": "known",
			"x": base64.RawURLEncoding.EncodeToString(pub),
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	v, err := NewVerifier(
		WithJWKSURL("https://user:secretpass@example.invalid/keys?api_key=tok123"),
		WithRefreshCooldown(time.Hour),
	)
	if err != nil {
		t.Fatal(err)
	}
	v.httpClient.Transport = transportFunc(func(*http.Request) (*http.Response, error) {
		calls.Add(1)
		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       io.NopCloser(strings.NewReader(string(jwksBody))),
			Header:     http.Header{},
		}, nil
	})

	// Unknown kid triggers one fetch and arms the long unknown-kid cooldown.
	tok := jwt.NewWithClaims(jwt.SigningMethodEdDSA, jwt.MapClaims{
		"sub": "mallory", "exp": time.Now().Add(time.Hour).Unix(),
	})
	tok.Header["kid"] = "unknown-1"
	raw, err := tok.SignedString(priv)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = v.Authenticate(t.Context(), contract.Credentials{Token: raw})
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected 1 fetch from unknown kid, got %d", got)
	}
	// Second unknown kid is rate-limited.
	tok.Header["kid"] = "unknown-2"
	raw2, err := tok.SignedString(priv)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = v.Authenticate(t.Context(), contract.Credentials{Token: raw2})
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected unknown-kid cooldown to suppress fetch, got %d", got)
	}
	// Scheduled/forced refresh is NOT starved by unknown-kid cooldown.
	if err := v.refreshJWKS(t.Context(), true); err != nil {
		t.Fatalf("forced refresh failed: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected forced refresh to proceed despite unknown-kid cooldown, got %d", got)
	}

	// Sanitize *url.Error credentials/query in fetchJWKS error.
	v.httpClient.Transport = transportFunc(func(*http.Request) (*http.Response, error) {
		return nil, &url.Error{
			Op:  "Get",
			URL: "https://user:secretpass@example.invalid/keys?api_key=tok123",
			Err: context.DeadlineExceeded,
		}
	})
	_, err = v.fetchJWKS(t.Context())
	if err == nil {
		t.Fatal("expected fetchJWKS error")
	}
	if strings.Contains(err.Error(), "secretpass") || strings.Contains(err.Error(), "tok123") {
		t.Fatalf("fetchJWKS leaked credentials/query: %v", err)
	}
}

func TestStopCancelsInflightImmediatelyBeforeWaitingOnWG(t *testing.T) {
	v, err := NewVerifier(
		WithJWKSURL("https://example.invalid/keys"),
		WithRefreshInterval(5*time.Millisecond),
		WithHTTPTimeout(5*time.Second),
	)
	if err != nil {
		t.Fatal(err)
	}
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	started := make(chan struct{})
	v.httpClient.Transport = transportFunc(func(r *http.Request) (*http.Response, error) {
		if calls.Add(1) == 1 {
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"keys":[{"kty":"OKP","crv":"Ed25519","kid":"k","x":"` + base64.RawURLEncoding.EncodeToString(pub) + `"}]}`)),
				Header:     http.Header{},
			}, nil
		}
		if calls.Load() == 2 {
			close(started)
		}
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	if err := v.OnStart(t.Context()); err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("periodic refresh did not start")
	}
	start := time.Now()
	stopCtx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if err := v.OnStop(stopCtx); err != nil {
		t.Fatalf("OnStop deadlocked or timed out: %v", err)
	}
	if time.Since(start) > 400*time.Millisecond {
		t.Fatalf("OnStop waited too long: %v", time.Since(start))
	}
}
