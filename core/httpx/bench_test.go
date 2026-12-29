package httpx_test

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/RunningShrimp/ggo/core/httpx"
)

func BenchmarkStaticGET(b *testing.B) {
	s, err := httpx.New(httpx.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		b.Fatal(err)
	}
	httpx.Get(s, "/ping", func(context.Context, httpx.Empty) (map[string]string, error) {
		return map[string]string{"ok": "1"}, nil
	}, httpx.Public())
	if err := s.Build(); err != nil {
		b.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	rec := httptest.NewRecorder()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec.Body.Reset()
		clear(rec.Header())
		rec.Code = 0
		s.ServeHTTP(rec, req)
	}
}

func BenchmarkBindValidatePOST(b *testing.B) {
	type Req struct {
		ID   string `path:"id" json:"-" validate:"required"`
		Page int    `query:"page" json:"-" default:"1" validate:"min=1,max=100"`
		SKU  string `json:"sku" validate:"required,min=2,max=16"`
	}
	s, err := httpx.New(httpx.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))))
	if err != nil {
		b.Fatal(err)
	}
	httpx.Post(s, "/orders/{id}", func(_ context.Context, r Req) (map[string]string, error) {
		return map[string]string{"id": r.ID, "sku": r.SKU}, nil
	}, httpx.Public())
	if err := s.Build(); err != nil {
		b.Fatal(err)
	}
	payload := []byte(`{"sku":"ABC-123"}`)
	req := httptest.NewRequest(http.MethodPost, "/orders/42?page=2", nil)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		req.Body = io.NopCloser(bytes.NewReader(payload))
		req.ContentLength = int64(len(payload))
		rec.Body.Reset()
		clear(rec.Header())
		rec.Code = 0
		s.ServeHTTP(rec, req)
	}
}

func BenchmarkMiddlewareChain(b *testing.B) {
	s, err := httpx.New(
		httpx.WithLogger(slog.New(slog.NewTextHandler(io.Discard, nil))),
		httpx.WithMiddleware(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r)
			})
		}),
		httpx.WithPostAuthMiddleware(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				next.ServeHTTP(w, r)
			})
		}),
	)
	if err != nil {
		b.Fatal(err)
	}
	s.Raw(http.MethodGet, "/chain", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), httpx.Public())
	if err := s.Build(); err != nil {
		b.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/chain", nil)
	rec := httptest.NewRecorder()
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rec.Body.Reset()
		clear(rec.Header())
		rec.Code = 0
		s.ServeHTTP(rec, req)
	}
}
