package oidc

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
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
