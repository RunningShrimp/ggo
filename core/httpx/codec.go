package httpx

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sync"

	"github.com/RunningShrimp/ggo/core/contract"
)

// Empty marks endpoints with no request body or no response body (default 204).
type Empty struct{}

type statusError struct {
	status int
	ce     *contract.Error
}

func (e *statusError) Error() string { return e.ce.Error() }
func (e *statusError) Unwrap() error { return e.ce }

const maxPooledBuf = 64 << 10

var (
	respBufPool     = sync.Pool{New: func() any { return new(bytes.Buffer) }}
	jsonContentType = [1]string{"application/json; charset=utf-8"}
)

func getBuf() *bytes.Buffer { return respBufPool.Get().(*bytes.Buffer) }

func putBuf(b *bytes.Buffer) {
	if b.Cap() <= maxPooledBuf {
		b.Reset()
		respBufPool.Put(b)
	}
}

// ResponseCodec encodes successful HTTP responses.
type ResponseCodec interface {
	Encode(w http.ResponseWriter, r *http.Request, status int, payload any) error
}

// ErrorCodec encodes resolved structured errors into HTTP responses.
type ErrorCodec interface {
	EncodeError(w http.ResponseWriter, r *http.Request, err *contract.Error, status int, reqID, traceID string) error
}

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
	h := w.Header()
	h["Content-Type"] = jsonContentType[0:1:1]
	h["X-Content-Type-Options"] = securityHeaders[0:1:1]
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(struct {
		Error errorWire `json:"error"`
	}{errorWire{code, msg, hint, fields, reqID, traceID}})
}

type jsonResponseCodec struct{}

func (jsonResponseCodec) Encode(w http.ResponseWriter, _ *http.Request, status int, payload any) error {
	if status == http.StatusNoContent || payload == nil {
		w.WriteHeader(status)
		return nil
	}
	buf := getBuf()
	defer putBuf(buf)
	if err := json.NewEncoder(buf).Encode(payload); err != nil {
		return err
	}
	w.Header()["Content-Type"] = jsonContentType[0:1:1]
	w.WriteHeader(status)
	_, err := w.Write(buf.Bytes())
	return err
}
