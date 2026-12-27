package httpx_test

import (
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestContractIDsFromHTTP(t *testing.T) {
	s, err := httpx.New()
	if err != nil {
		t.Fatal(err)
	}
	const tid = "1234567890abcdef1234567890abcdef"
	var rid string
	s.Raw("GET", "/ctx", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rid = contract.RequestIDFromContext(r.Context())
		if contract.TraceIDFromContext(r.Context()) != tid {
			t.Error("missing trace ID")
		}
	}), httpx.Public())
	if err = s.Build(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/ctx", nil)
	req.Header.Set("Traceparent", "00-"+tid+"-1234567890abcdef-01")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if rid == "" || rid != w.Header().Get("X-Request-Id") {
		t.Fatal("request ID mismatch")
	}
}
