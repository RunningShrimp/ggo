package obshttp

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

type statusCaptureWriter struct {
	codes []int
}

func (w *statusCaptureWriter) Header() http.Header         { return http.Header{} }
func (w *statusCaptureWriter) Write(b []byte) (int, error) { return len(b), nil }
func (w *statusCaptureWriter) WriteHeader(code int)        { w.codes = append(w.codes, code) }

func TestStatusRecorderCapturesFirstFinalStatusAndSupportsFlush(t *testing.T) {
	interim := &statusCaptureWriter{}
	irec := NewStatusRecorder(interim)
	irec.WriteHeader(http.StatusEarlyHints)
	if irec.Status() != 0 {
		t.Fatalf("interim 1xx should not commit status, got %d", irec.Status())
	}
	irec.WriteHeader(http.StatusCreated)
	irec.WriteHeader(http.StatusInternalServerError)
	if irec.Status() != http.StatusCreated {
		t.Fatalf("status = %d, want %d", irec.Status(), http.StatusCreated)
	}

	rr := httptest.NewRecorder()
	rec := NewStatusRecorder(rr)
	if rec.Unwrap() != rr {
		t.Fatal("Unwrap did not return underlying ResponseWriter")
	}
	rec.WriteHeader(http.StatusCreated)
	rec.WriteHeader(http.StatusInternalServerError)
	if _, err := rec.Write([]byte("ok")); err != nil {
		t.Fatal(err)
	}
	rec.Flush()
	if rec.Status() != http.StatusCreated {
		t.Fatalf("status = %d, want %d", rec.Status(), http.StatusCreated)
	}
	if !rr.Flushed {
		t.Fatal("expected underlying recorder to be flushed")
	}
}

func TestStatusRecorderDefaultsTo200OnWriteAndCaptures101(t *testing.T) {
	rec := NewStatusRecorder(httptest.NewRecorder())
	if _, err := rec.Write([]byte("hello")); err != nil {
		t.Fatal(err)
	}
	if rec.Status() != http.StatusOK {
		t.Fatalf("status = %d, want 200", rec.Status())
	}
	upgrade := NewStatusRecorder(httptest.NewRecorder())
	upgrade.WriteHeader(http.StatusSwitchingProtocols)
	if upgrade.Status() != http.StatusSwitchingProtocols {
		t.Fatalf("status = %d, want 101", upgrade.Status())
	}
}

func TestStatusRecorderFlushBeforeWrite(t *testing.T) {
	rr := httptest.NewRecorder()
	rec := NewStatusRecorder(rr)
	rec.Flush()
	if !rr.Flushed {
		t.Fatal("expected underlying recorder to be flushed")
	}
	if rec.Status() != http.StatusOK {
		t.Fatalf("status after Flush() = %d, want 200", rec.Status())
	}

	noFlush := &statusCaptureWriter{}
	nfRec := NewStatusRecorder(noFlush)
	nfRec.Flush()
	if nfRec.Status() != 0 {
		t.Fatalf("status after unsupported Flush() = %d, want 0", nfRec.Status())
	}
}

func TestNormalizeMethod(t *testing.T) {
	for _, m := range []string{
		http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodHead, http.MethodOptions,
	} {
		if got := NormalizeMethod(m); got != m {
			t.Fatalf("NormalizeMethod(%q) = %q", m, got)
		}
	}
	if got := NormalizeMethod("BREW"); got != "OTHER" {
		t.Fatalf("NormalizeMethod(BREW) = %q, want OTHER", got)
	}
}
