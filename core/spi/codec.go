package spi

import (
	"context"
	"net/http"

	"github.com/RunningShrimp/ggo/core/contract"
)

// TraceExtractor extracts trace and span identifiers from ctx without coupling to OTel.
type TraceExtractor func(ctx context.Context) (traceID, spanID string)

// ResponseCodec encodes successful HTTP responses.
type ResponseCodec interface {
	Encode(w http.ResponseWriter, r *http.Request, status int, payload any) error
}

// ErrorCodec encodes resolved structured errors into HTTP responses.
type ErrorCodec interface {
	EncodeError(w http.ResponseWriter, r *http.Request, err *contract.Error, status int, reqID, traceID string) error
}
