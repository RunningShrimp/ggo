package spi

import (
	"encoding/json"
	"net/http"

	"github.com/RunningShrimp/ggo/core/contract"
)

// NewJSONErrorCodec returns the default JSON ErrorCodec that redacts non-public
// error details (KindInternal, KindUnknown, and KindUnavailable).
func NewJSONErrorCodec() ErrorCodec { return jsonErrorCodec{} }

type errorWire struct {
	Code      string                    `json:"code"`
	Message   string                    `json:"message"`
	Hint      string                    `json:"hint,omitempty"`
	Fields    []contract.FieldViolation `json:"fields,omitempty"`
	RequestID string                    `json:"request_id,omitempty"`
	TraceID   string                    `json:"trace_id,omitempty"`
}

type jsonErrorCodec struct{}

func redactErrorWire(ce *contract.Error) (code, msg, hint string, fields []contract.FieldViolation) {
	kind := ce.Kind()
	if kind.Public() && kind != contract.KindUnavailable {
		return ce.Code(), ce.Message(), ce.Hint(), ce.Fields()
	}
	switch ce.Code() {
	case "SERVICE_MISCONFIGURED":
		return "SERVICE_MISCONFIGURED", "service misconfigured", "", nil
	case "REQUEST_CANCELED":
		return "REQUEST_CANCELED", "request canceled", "", nil
	case "GATEWAY_TIMEOUT":
		return "GATEWAY_TIMEOUT", "gateway timeout", "", nil
	default:
		if kind == contract.KindUnavailable {
			return kind.DefaultCode(), "service unavailable", "", nil
		}
		return kind.DefaultCode(), "internal server error", "", nil
	}
}

func (jsonErrorCodec) EncodeError(w http.ResponseWriter, _ *http.Request, ce *contract.Error, status int, reqID, traceID string) error {
	if ce == nil {
		ce = contract.NewError(contract.KindInternal, "", "internal server error")
	}
	if status <= 0 {
		status = ce.HTTPStatus()
	}
	code, msg, hint, fields := redactErrorWire(ce)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(struct {
		Error errorWire `json:"error"`
	}{errorWire{code, msg, hint, fields, reqID, traceID}})
}
