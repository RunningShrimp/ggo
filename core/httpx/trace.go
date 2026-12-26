// Package httpx provides a net/http transport adapter with Go 1.22+ native routing,
// fixed-order middleware pipeline, zero-unsafe compiled binding and validation,
// streaming/multipart helpers, and host.Transport integration.
package httpx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
)

type reqStateKey struct{}

// reqState holds mutable per-request metadata shared between AccessLog, AuthGate,
// and PostAuthMiddleware while keeping contract.ContextWithPrincipal immutable.
type reqState struct {
	requestID    string
	traceID      string
	routePattern string
	principal    string
}

func withReqState(ctx context.Context, st *reqState) context.Context {
	return context.WithValue(ctx, reqStateKey{}, st)
}

func reqStateFromContext(ctx context.Context) *reqState {
	st, _ := ctx.Value(reqStateKey{}).(*reqState)
	return st
}

// RequestIDFromContext returns the request ID assigned by RequestID middleware.
func RequestIDFromContext(ctx context.Context) string {
	if st := reqStateFromContext(ctx); st != nil {
		return st.requestID
	}
	return ""
}

// TraceIDFromContext returns the extracted trace ID, if any.
func TraceIDFromContext(ctx context.Context) string {
	if st := reqStateFromContext(ctx); st != nil {
		return st.traceID
	}
	return ""
}

// RoutePattern returns the matched low-cardinality route pattern for ctx.
func RoutePattern(ctx context.Context) string {
	if st := reqStateFromContext(ctx); st != nil {
		return st.routePattern
	}
	return ""
}

func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// ParseTraceparent parses a W3C traceparent header strictly with zero allocations.
// Rejects bad length, version "ff", uppercase hex, and all-zero trace/span IDs.
func ParseTraceparent(h string) (traceID, spanID string, ok bool) {
	if len(h) != 55 || h[2] != '-' || h[35] != '-' || h[52] != '-' {
		return "", "", false
	}
	ver := h[0:2]
	if !isLowerHex(ver) || ver == "ff" {
		return "", "", false
	}
	tid, sid, flags := h[3:35], h[36:52], h[53:55]
	if !isLowerHexNonZero(tid) || !isLowerHexNonZero(sid) || !isLowerHex(flags) {
		return "", "", false
	}
	return tid, sid, true
}

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func isLowerHexNonZero(s string) bool {
	nonZero := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= '1' && c <= '9' || c >= 'a' && c <= 'f' {
			nonZero = true
		} else if c != '0' {
			return false
		}
	}
	return nonZero
}
