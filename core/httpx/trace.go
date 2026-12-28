// Package httpx provides a net/http transport adapter with Go 1.22+ native routing,
// fixed-order middleware, zero-unsafe compiled binding/validation, and host.Transport support.
package httpx

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"

	"github.com/RunningShrimp/ggo/core/contract"
)

type reqStateKey struct{}

type reqState struct {
	mu           sync.RWMutex
	requestID    string
	traceID      string
	routePattern string
	principal    string
}

func reqStateFromContext(ctx context.Context) *reqState {
	st, _ := ctx.Value(reqStateKey{}).(*reqState)
	return st
}

// Deprecated: use contract.RequestIDFromContext.
func RequestIDFromContext(ctx context.Context) string { return contract.RequestIDFromContext(ctx) }

// Deprecated: use contract.TraceIDFromContext.
func TraceIDFromContext(ctx context.Context) string { return contract.TraceIDFromContext(ctx) }

// RoutePattern returns the matched low-cardinality route pattern for ctx.
func RoutePattern(ctx context.Context) string {
	if st := reqStateFromContext(ctx); st != nil {
		st.mu.RLock()
		pat := st.routePattern
		st.mu.RUnlock()
		return pat
	}
	return ""
}

func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// ParseTraceparent parses a W3C traceparent header strictly with zero allocations.
func ParseTraceparent(h string) (traceID, spanID string, ok bool) {
	if len(h) != 55 || h[2] != '-' || h[35] != '-' || h[52] != '-' {
		return "", "", false
	}
	ver, tid, sid, flags := h[0:2], h[3:35], h[36:52], h[53:55]
	if !isLowerHex(ver, false) || ver == "ff" || !isLowerHex(tid, true) || !isLowerHex(sid, true) || !isLowerHex(flags, false) {
		return "", "", false
	}
	return tid, sid, true
}

func isLowerHex(s string, requireNonZero bool) bool {
	nonZero := !requireNonZero
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= '1' && c <= '9') || (c >= 'a' && c <= 'f') {
			nonZero = true
		} else if c != '0' {
			return false
		}
	}
	return nonZero
}
