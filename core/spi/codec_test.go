package spi_test

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
)

func TestDefaultJSONErrorCodec(t *testing.T) {
	w := httptest.NewRecorder()
	ce := contract.NewError(contract.KindForbidden, "NO", "denied").WithHint("request access")
	if err := spi.NewJSONErrorCodec().EncodeError(w, httptest.NewRequest("GET", "/", nil), ce, 403, "r", "t"); err != nil {
		t.Fatal(err)
	}
	var wire struct{ Error map[string]string }
	if err := json.Unmarshal(w.Body.Bytes(), &wire); err != nil {
		t.Fatal(err)
	}
	if w.Code != 403 || w.Header().Get("X-Content-Type-Options") != "nosniff" || wire.Error["request_id"] != "r" || wire.Error["trace_id"] != "t" || wire.Error["hint"] != "request access" || wire.Error["code"] != "NO" {
		t.Fatal(w.Result().Header, wire)
	}
}
