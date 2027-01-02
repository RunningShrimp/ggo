// Package obshttp provides shared HTTP response status recording and method
// normalization helpers for contrib/obs adapters.
package obshttp

import "net/http"

const otherMethod = "OTHER"

// StatusRecorder wraps an http.ResponseWriter to capture the first final status
// code while preserving http.Flusher and http.ResponseController unwrapping.
type StatusRecorder struct {
	http.ResponseWriter
	status int
}

// NewStatusRecorder wraps w to capture its first final HTTP status code.
func NewStatusRecorder(w http.ResponseWriter) *StatusRecorder {
	return &StatusRecorder{ResponseWriter: w}
}

// Status returns the captured final status code, or 0 if none was written.
func (r *StatusRecorder) Status() int { return r.status }

// Unwrap exposes the underlying http.ResponseWriter.
func (r *StatusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Flush forwards flush calls through http.ResponseController.
func (r *StatusRecorder) Flush() {
	if err := http.NewResponseController(r.ResponseWriter).Flush(); err == nil && r.status == 0 {
		r.status = http.StatusOK
	}
}

// WriteHeader records the first final HTTP status code and delegates the call.
func (r *StatusRecorder) WriteHeader(code int) {
	if code >= 100 && code < 200 && code != http.StatusSwitchingProtocols {
		r.ResponseWriter.WriteHeader(code)
		return
	}
	if r.status == 0 {
		r.status = code
	}
	r.ResponseWriter.WriteHeader(code)
}

// Write records status 200 if headers have not yet been written and delegates b.
func (r *StatusRecorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.ResponseWriter.Write(b)
}

// NormalizeMethod preserves standard HTTP methods and maps others to "OTHER".
func NormalizeMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodHead, http.MethodOptions:
		return method
	default:
		return otherMethod
	}
}
