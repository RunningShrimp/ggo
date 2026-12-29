package pricing

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRemoteQuoteLimitsBodyAndReusesConn(t *testing.T) {
	t.Run("oversized_body_rejected", func(t *testing.T) {
		big := `{"sku":"` + strings.Repeat("x", maxQuoteBodyBytes+1024) + `","unit_cents":100,"stock":1}`
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(big))
		}))
		defer ts.Close()
		r, err := NewRemote(WithBaseURL(ts.URL))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Quote(t.Context(), "t1", "sku-big", 1); err == nil {
			t.Fatal("expected oversized response body to fail decoding")
		}
	})

	t.Run("non_200_drains_body_for_keepalive", func(t *testing.T) {
		var calls atomic.Int32
		var firstAddr string
		var reused atomic.Bool
		ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			n := calls.Add(1)
			if n == 1 {
				firstAddr = req.RemoteAddr
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(strings.Repeat("e", 512)))
				return
			}
			if req.RemoteAddr == firstAddr {
				reused.Store(true)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"sku":"sku-ok","unit_cents":100,"stock":5}`))
		}))
		defer ts.Close()
		r, err := NewRemote(WithBaseURL(ts.URL))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.Quote(context.Background(), "t1", "missing", 1); err == nil {
			t.Fatal("expected 404 error")
		}
		q, err := r.Quote(context.Background(), "t1", "sku-ok", 1)
		if err != nil || q.UnitCents != 100 {
			t.Fatalf("second Quote = (%+v, %v), want UnitCents=100", q, err)
		}
		if !reused.Load() {
			t.Fatal("expected HTTP/1.1 keep-alive connection reuse after drained non-200 response")
		}
	})
}
