package httpx

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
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

var respBufPool = sync.Pool{New: func() any { return new(bytes.Buffer) }}

func getBuf() *bytes.Buffer { return respBufPool.Get().(*bytes.Buffer) }

func putBuf(b *bytes.Buffer) {
	if b.Cap() > maxPooledBuf {
		return
	}
	b.Reset()
	respBufPool.Put(b)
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
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, err := w.Write(buf.Bytes())
	return err
}

type errorWire struct {
	Code      string                    `json:"code"`
	Message   string                    `json:"message"`
	Hint      string                    `json:"hint,omitempty"`
	Fields    []contract.FieldViolation `json:"fields,omitempty"`
	RequestID string                    `json:"request_id,omitempty"`
	TraceID   string                    `json:"trace_id,omitempty"`
}

type jsonErrorCodec struct{}

func (jsonErrorCodec) EncodeError(w http.ResponseWriter, _ *http.Request, ce *contract.Error, status int, reqID, traceID string) error {
	buf := getBuf()
	defer putBuf(buf)
	env := struct {
		Error errorWire `json:"error"`
	}{Error: errorWire{
		Code:      ce.Code(),
		Message:   ce.Message(),
		Hint:      ce.Hint(),
		Fields:    ce.Fields(),
		RequestID: reqID,
		TraceID:   traceID,
	}}
	_ = json.NewEncoder(buf).Encode(env)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, err := w.Write(buf.Bytes())
	return err
}

// Stream writes a streaming response with explicit Content-Type and flush helper
// backed by http.NewResponseController (penetrating statusWriter.Unwrap).
func Stream(w http.ResponseWriter, status int, contentType string, fn func(out io.Writer, flush func() error) error) error {
	if contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	w.WriteHeader(status)
	rc := http.NewResponseController(w)
	return fn(w, rc.Flush)
}

// BindMultipart validates multipart/form-data Content-Type and parses the form,
// preserving *http.MaxBytesError as HTTP 413.
func BindMultipart(r *http.Request, maxMemory int64) (*multipart.Form, error) {
	mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mt != "multipart/form-data" {
		return nil, &statusError{
			status: http.StatusBadRequest,
			ce:     contract.NewError(contract.KindInvalidArgument, "INVALID_MULTIPART", "expected multipart/form-data"),
		}
	}
	if err := r.ParseMultipartForm(maxMemory); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return nil, &statusError{
				status: http.StatusRequestEntityTooLarge,
				ce:     contract.NewError(contract.KindInvalidArgument, "PAYLOAD_TOO_LARGE", "request body too large"),
			}
		}
		return nil, &statusError{
			status: http.StatusBadRequest,
			ce:     contract.NewError(contract.KindInvalidArgument, "INVALID_MULTIPART", "invalid multipart form"),
		}
	}
	return r.MultipartForm, nil
}
