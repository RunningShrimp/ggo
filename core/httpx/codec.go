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

var respBufPool = sync.Pool{New: func() any { return new(bytes.Buffer) }}

func getBuf() *bytes.Buffer { return respBufPool.Get().(*bytes.Buffer) }

func putBuf(b *bytes.Buffer) {
	if b.Cap() <= maxPooledBuf {
		b.Reset()
		respBufPool.Put(b)
	}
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
