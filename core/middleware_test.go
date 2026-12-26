package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPanicHasRequestIDAndAccessLog(t *testing.T) {
	var logBuf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logBuf, nil))

	a, err := NewApp(WithLogger(log), WithModules(fnModule{"panic", func(r *Router) {
		Get(r, "/boom", func(*Context, *Empty) (*Empty, error) {
			panic("kaboom")
		}, Public())
	}}))
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}

	rec := doReq(t, a.Handler(), http.MethodGet, "/boom", nil, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}

	hdrID := rec.Header().Get("X-Request-Id")
	if hdrID == "" {
		t.Fatal("missing X-Request-Id response header")
	}

	bodyErr := errBody(t, rec)
	bodyID, _ := bodyErr["request_id"].(string)
	if bodyID != hdrID {
		t.Fatalf("body request_id = %q, header X-Request-Id = %q", bodyID, hdrID)
	}

	var foundAccess bool
	var foundPanic bool
	for _, line := range strings.Split(strings.TrimSpace(logBuf.String()), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("bad log line %q: %v", line, err)
		}
		switch entry["msg"] {
		case "request":
			foundAccess = true
			if entry["request_id"] != hdrID {
				t.Errorf("access log request_id = %v, want %q", entry["request_id"], hdrID)
			}
			if status, _ := entry["status"].(float64); int(status) != http.StatusInternalServerError {
				t.Errorf("access log status = %v, want 500", entry["status"])
			}
		case "panic recovered":
			foundPanic = true
			if entry["request_id"] != hdrID {
				t.Errorf("panic log request_id = %v, want %q", entry["request_id"], hdrID)
			}
		}
	}
	if !foundAccess {
		t.Fatalf("expected access log entry for panicking request; logs=%s", logBuf.String())
	}
	if !foundPanic {
		t.Fatalf("expected panic recovered log entry; logs=%s", logBuf.String())
	}
}

func TestStatusWriter1xxAndRecoverCommitted(t *testing.T) {
	rec := httptest.NewRecorder()
	sw := &statusWriter{ResponseWriter: rec, status: http.StatusOK}
	sw.WriteHeader(http.StatusEarlyHints)
	if sw.Committed() {
		t.Fatal("1xx informational header must not lock committed=true")
	}
	sw.WriteHeader(http.StatusCreated)
	if !sw.Committed() || sw.status != http.StatusCreated {
		t.Fatalf("expected committed=true status=201, got committed=%v status=%d", sw.Committed(), sw.status)
	}

	// Recover must not write error JSON when response is already committed.
	var logBuf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logBuf, nil))
	mw := chainMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("partial"))
		panic("after-write")
	}), []Middleware{AccessLogMiddleware(log), RecoverMiddleware(log)})
	rec2 := httptest.NewRecorder()
	mw.ServeHTTP(rec2, httptest.NewRequest(http.MethodGet, "/partial", nil))
	if rec2.Body.String() != "partial" {
		t.Fatalf("expected untouched partial body, got %q", rec2.Body.String())
	}
}

func TestMaxBodyAlwaysWraps(t *testing.T) {
	var readErr error
	h := MaxBodyMiddleware(2)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		buf := make([]byte, 8)
		_, readErr = r.Body.Read(buf)
	}))
	// Declare ContentLength=2 while actual reader yields 6 bytes.
	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader("abcdef"))
	req.ContentLength = 2
	h.ServeHTTP(httptest.NewRecorder(), req)
	var mbe *http.MaxBytesError
	if readErr == nil || !errors.As(readErr, &mbe) {
		t.Fatalf("expected *http.MaxBytesError even when ContentLength <= limit, got %v", readErr)
	}
}

func TestCanceledRequestLogsAtInfo(t *testing.T) {
	var logBuf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logBuf, nil))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/cancel", nil)
	ge, status := resolveError(context.Canceled, nil)
	writeError(rec, req, ge, status, "req_1", "", true, log)
	if status != 499 {
		t.Fatalf("status = %d, want 499", status)
	}
	var entry map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(logBuf.Bytes()), &entry); err != nil {
		t.Fatalf("bad log JSON: %v", err)
	}
	if entry["level"] != "INFO" {
		t.Fatalf("499 log level = %v, want INFO", entry["level"])
	}
}

type nonFlushWriter struct {
	header http.Header
	code   int
}

func (w *nonFlushWriter) Header() http.Header         { return w.header }
func (w *nonFlushWriter) Write(b []byte) (int, error) { return len(b), nil }
func (w *nonFlushWriter) WriteHeader(code int)        { w.code = code }

func TestRawFlushThenPanicDoesNotCorruptResponse(t *testing.T) {
	var logBuf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logBuf, nil))

	a, err := NewApp(WithLogger(log), WithModules(fnModule{"stream", func(r *Router) {
		Raw(r, http.MethodGet, "/flush-panic", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if ferr := http.NewResponseController(w).Flush(); ferr != nil {
				t.Errorf("Flush() error: %v", ferr)
			}
			panic("after-flush")
		}), Public())
	}}))
	if err != nil {
		t.Fatalf("NewApp: %v", err)
	}

	rec := doReq(t, a.Handler(), http.MethodGet, "/flush-panic", nil, nil)
	if !rec.Flushed {
		t.Fatal("expected underlying ResponseRecorder to be flushed")
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("RecoverMiddleware corrupted flushed response with body %q", rec.Body.String())
	}

	var foundAccess, foundPanic bool
	for _, line := range strings.Split(strings.TrimSpace(logBuf.String()), "\n") {
		if line == "" {
			continue
		}
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("bad log line %q: %v", line, err)
		}
		switch entry["msg"] {
		case "request":
			foundAccess = true
			if status, _ := entry["status"].(float64); int(status) != http.StatusOK {
				t.Errorf("access log status = %v, want 200", entry["status"])
			}
		case "panic recovered":
			foundPanic = true
		}
	}
	if !foundAccess || !foundPanic {
		t.Fatalf("expected both access and panic logs, got: %s", logBuf.String())
	}

	// Unsupported Flush must not mark statusWriter as committed.
	sw := &statusWriter{ResponseWriter: &nonFlushWriter{header: make(http.Header)}, status: http.StatusOK}
	if ferr := http.NewResponseController(sw).Flush(); !errors.Is(ferr, http.ErrNotSupported) {
		t.Fatalf("expected ErrNotSupported, got %v", ferr)
	}
	if sw.Committed() {
		t.Fatal("unsupported Flush must not lock committed=true")
	}
}
