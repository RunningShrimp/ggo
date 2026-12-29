package httpx_test

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
)

func TestDefaultJSONErrorCodec(t *testing.T) {
	w := httptest.NewRecorder()
	ce := contract.NewError(contract.KindForbidden, "NO", "denied").WithHint("request access")
	if err := httpx.NewJSONErrorCodec().EncodeError(w, httptest.NewRequest("GET", "/", nil), ce, 403, "r", "t"); err != nil {
		t.Fatal(err)
	}
	var wire struct{ Error map[string]string }
	if err := json.Unmarshal(w.Body.Bytes(), &wire); err != nil {
		t.Fatal(err)
	}
	if w.Code != 403 || w.Header().Get("X-Content-Type-Options") != "nosniff" ||
		wire.Error["request_id"] != "r" || wire.Error["trace_id"] != "t" ||
		wire.Error["hint"] != "request access" || wire.Error["code"] != "NO" {
		t.Fatal(w.Result().Header, wire)
	}
}

func TestDefaultJSONErrorCodecRedactsNonPublic(t *testing.T) {
	codec := httpx.NewJSONErrorCodec()
	cases := []struct {
		name     string
		ce       *contract.Error
		wantCode string
		wantMsg  string
	}{
		{
			"internal",
			contract.NewError(contract.KindInternal, "DB_LEAK", "password=hunter2").WithHint("secret"),
			"INTERNAL_ERROR", "internal server error",
		},
		{
			"unknown",
			contract.NewError(contract.KindUnknown, "UNK_LEAK", "dsn=postgres://x"),
			"INTERNAL_ERROR", "internal server error",
		},
		{
			"unavailable",
			contract.NewError(contract.KindUnavailable, "REDIS_LEAK", "redis://secret:6379").WithHint("retry"),
			"SERVICE_UNAVAILABLE", "service unavailable",
		},
		{
			"misconfigured preserved",
			contract.NewError(contract.KindInternal, "SERVICE_MISCONFIGURED", "service misconfigured"),
			"SERVICE_MISCONFIGURED", "service misconfigured",
		},
		{
			"canceled preserved",
			contract.NewError(contract.KindUnknown, "REQUEST_CANCELED", "request canceled"),
			"REQUEST_CANCELED", "request canceled",
		},
		{
			"timeout preserved",
			contract.NewError(contract.KindUnavailable, "GATEWAY_TIMEOUT", "gateway timeout"),
			"GATEWAY_TIMEOUT", "gateway timeout",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			if err := codec.EncodeError(w, httptest.NewRequest("GET", "/", nil), tc.ce, 0, "r", "t"); err != nil {
				t.Fatal(err)
			}
			body := w.Body.String()
			if strings.Contains(body, "hunter2") || strings.Contains(body, "secret") || strings.Contains(body, "dsn=") {
				t.Fatalf("leaked sensitive detail: %s", body)
			}
			var wire struct{ Error map[string]string }
			if err := json.Unmarshal(w.Body.Bytes(), &wire); err != nil {
				t.Fatal(err)
			}
			if wire.Error["code"] != tc.wantCode || wire.Error["message"] != tc.wantMsg || wire.Error["hint"] != "" {
				t.Fatalf("got %+v, want code=%q msg=%q", wire.Error, tc.wantCode, tc.wantMsg)
			}
		})
	}
}
