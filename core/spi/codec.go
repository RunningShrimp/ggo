package spi

import (
	"encoding/json"
	"net/http"

	"github.com/RunningShrimp/ggo/core/contract"
)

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

func (jsonErrorCodec) EncodeError(w http.ResponseWriter, _ *http.Request, ce *contract.Error, status int, reqID, traceID string) error {
	if ce == nil {
		ce = contract.NewError(contract.KindInternal, "", "internal server error")
	}
	if status <= 0 {
		status = ce.HTTPStatus()
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	return json.NewEncoder(w).Encode(struct {
		Error errorWire `json:"error"`
	}{errorWire{ce.Code(), ce.Message(), ce.Hint(), ce.Fields(), reqID, traceID}})
}
