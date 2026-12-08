package core

import (
	"context"
	"errors"
	"net/http"
	"testing"
)

func TestErrorKindMappings(t *testing.T) {
	cases := []struct {
		k      ErrorKind
		status int
		code   string
		name   string
	}{
		{KindInvalidArgument, http.StatusBadRequest, "INVALID_ARGUMENT", "invalid_argument"},
		{KindUnauthenticated, http.StatusUnauthorized, "UNAUTHENTICATED", "unauthenticated"},
		{KindForbidden, http.StatusForbidden, "FORBIDDEN", "forbidden"},
		{KindNotFound, http.StatusNotFound, "NOT_FOUND", "not_found"},
		{KindConflict, http.StatusConflict, "CONFLICT", "conflict"},
		{KindRateLimited, http.StatusTooManyRequests, "RATE_LIMITED", "rate_limited"},
		{KindInternal, http.StatusInternalServerError, "INTERNAL_ERROR", "internal"},
		{KindUnavailable, http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "unavailable"},
		{KindUnknown, http.StatusInternalServerError, "INTERNAL_ERROR", "unknown"},
		{ErrorKind(99), http.StatusInternalServerError, "INTERNAL_ERROR", "unknown"},
	}
	for _, tc := range cases {
		if got := tc.k.HTTPStatus(); got != tc.status {
			t.Errorf("kind %d status = %d want %d", tc.k, got, tc.status)
		}
		if got := tc.k.DefaultCode(); got != tc.code {
			t.Errorf("kind %d code = %q want %q", tc.k, got, tc.code)
		}
		if got := tc.k.String(); got != tc.name {
			t.Errorf("kind %d string = %q want %q", tc.k, got, tc.name)
		}
	}
}

func TestNewErrorDefaultsAndChaining(t *testing.T) {
	e := NewError(KindUnknown, "", "boom")
	if e.Kind != KindInternal {
		t.Fatalf("zero kind must coerce to internal, got %v", e.Kind)
	}
	if e.Code != "INTERNAL_ERROR" {
		t.Fatalf("empty code must default, got %q", e.Code)
	}

	e = NotFoundf("user %d", 7).
		WithHint("check the id").
		WithCause(errors.New("db: no rows")).
		WithViolations(FieldViolation{Field: "id", Rule: "required", Message: "missing"})
	if e.Code != "NOT_FOUND" || e.Hint != "check the id" {
		t.Fatalf("bad chain: %+v", e)
	}
	if len(e.Fields) != 1 {
		t.Fatalf("violations missing: %+v", e)
	}
	if want := "NOT_FOUND: user 7 (1 field violations)"; e.Error() != want {
		t.Fatalf("Error() = %q want %q", e.Error(), want)
	}

	var nilErr *Error
	if nilErr.Error() != "<nil>" {
		t.Fatalf("nil receiver = %q", nilErr.Error())
	}

	root := errors.New("connection refused")
	wrapped := NotFoundf("lookup failed").WithCause(root)
	if !errors.Is(wrapped, root) {
		t.Fatal("errors.Is must traverse Cause chain")
	}
	ge, ok := AsError(fmtWrap{err: wrapped})
	if !ok || ge.Code != "NOT_FOUND" {
		t.Fatalf("AsError through fmt wrap: %v %v", ge, ok)
	}
}

func TestResolveErrorBranches(t *testing.T) {
	sentinel := errors.New("quota exceeded")
	mapper := func(err error) *Error {
		if errors.Is(err, sentinel) {
			return NewError(KindRateLimited, "", "slow down")
		}
		return nil
	}

	cases := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"nil", nil, http.StatusInternalServerError, "INTERNAL_ERROR"},
		{"max bytes", &http.MaxBytesError{Limit: 10}, http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE"},
		{"canceled", context.Canceled, 499, "REQUEST_CANCELED"},
		{"deadline", context.DeadlineExceeded, http.StatusGatewayTimeout, "DEADLINE_EXCEEDED"},
		{"core error", Conflictf("dup"), http.StatusConflict, "CONFLICT"},
		{"wrapped core error", fmtWrap{err: Unauthenticatedf("no token")}, http.StatusUnauthorized, "UNAUTHENTICATED"},
		{"mapped", sentinel, http.StatusTooManyRequests, "RATE_LIMITED"},
		{"plain", errors.New("boom"), http.StatusInternalServerError, "INTERNAL_ERROR"},
	}
	for _, tc := range cases {
		ge, status := resolveError(tc.err, mapper)
		if status != tc.status {
			t.Errorf("%s: status = %d want %d", tc.name, status, tc.status)
		}
		if ge.Code != tc.code {
			t.Errorf("%s: code = %q want %q", tc.name, ge.Code, tc.code)
		}
	}
	// mapper 返回 nil 时应落到 Internal 兜底，且 Cause 保留原始错误。
	ge, status := resolveError(sentinel, func(error) *Error { return nil })
	if status != http.StatusInternalServerError || ge.Cause != sentinel {
		t.Fatalf("mapper nil fallback: %d %+v", status, ge)
	}
	// mapper 产物空 code 补默认码。
	ge, _ = resolveError(sentinel, func(error) *Error {
		return &Error{Kind: KindForbidden, Message: "no"}
	})
	if ge.Code != "FORBIDDEN" {
		t.Fatalf("empty mapped code = %q", ge.Code)
	}
}

type fmtWrap struct{ err error }

func (w fmtWrap) Error() string { return "wrapped: " + w.err.Error() }
func (w fmtWrap) Unwrap() error { return w.err }
