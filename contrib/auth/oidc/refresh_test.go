package oidc

import (
	"context"
	"errors"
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
