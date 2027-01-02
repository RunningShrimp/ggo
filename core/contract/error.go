// Package contract defines transport-agnostic error, principal, and auth contracts.
package contract

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
)

const internalErrorMessage = "internal server error"

// ErrorKind enumerates canonical error categories; 0 is reserved for KindUnknown.
type ErrorKind uint8

// Canonical ErrorKind values; KindUnknown (0) is the zero-value fallback.
const (
	KindUnknown ErrorKind = iota
	KindInvalidArgument
	KindUnauthenticated
	KindForbidden
	KindNotFound
	KindConflict
	KindRateLimited
	KindInternal
	KindUnavailable
)

type kindMeta struct {
	httpStatus            int
	grpcCode, defaultCode string
	name                  string
	logLevel              slog.Level
	public                bool
}

var kindTable = [9]kindMeta{
	KindUnknown:         {500, "UNKNOWN", "INTERNAL_ERROR", "unknown", slog.LevelError, false},
	KindInvalidArgument: {400, "INVALID_ARGUMENT", "INVALID_ARGUMENT", "invalid_argument", slog.LevelInfo, true},
	KindUnauthenticated: {401, "UNAUTHENTICATED", "UNAUTHENTICATED", "unauthenticated", slog.LevelInfo, true},
	KindForbidden:       {403, "PERMISSION_DENIED", "FORBIDDEN", "forbidden", slog.LevelWarn, true},
	KindNotFound:        {404, "NOT_FOUND", "NOT_FOUND", "not_found", slog.LevelInfo, true},
	KindConflict:        {409, "ALREADY_EXISTS", "CONFLICT", "conflict", slog.LevelInfo, true},
	KindRateLimited:     {429, "RESOURCE_EXHAUSTED", "RATE_LIMITED", "rate_limited", slog.LevelWarn, true},
	KindInternal:        {500, "INTERNAL", "INTERNAL_ERROR", "internal", slog.LevelError, false},
	KindUnavailable:     {503, "UNAVAILABLE", "SERVICE_UNAVAILABLE", "unavailable", slog.LevelError, false},
}

func lookupKindMeta(k ErrorKind) kindMeta {
	if int(k) < len(kindTable) {
		return kindTable[k]
	}
	return kindTable[KindUnknown]
}

// HTTPStatus returns the canonical HTTP status code for k.
func (k ErrorKind) HTTPStatus() int { return lookupKindMeta(k).httpStatus }

// GRPCCode returns the canonical gRPC status code name for k.
func (k ErrorKind) GRPCCode() string { return lookupKindMeta(k).grpcCode }

// DefaultCode returns the default machine-readable error code for k.
func (k ErrorKind) DefaultCode() string { return lookupKindMeta(k).defaultCode }

// LogLevel returns the default slog level used when logging k.
func (k ErrorKind) LogLevel() slog.Level { return lookupKindMeta(k).logLevel }

// Public reports whether k's message and hint are safe to expose externally.
func (k ErrorKind) Public() bool { return lookupKindMeta(k).public }

// String returns the snake_case category name of k.
func (k ErrorKind) String() string { return lookupKindMeta(k).name }

// ErrorSpec declares a documented error response for OpenAPI and contract diffs.
type ErrorSpec struct {
	Status      int
	Code        string
	Description string
}

// FieldViolation describes a single field validation failure.
type FieldViolation struct {
	Field   string `json:"field"`
	Rule    string `json:"rule"`
	Message string `json:"message"`
}

// Error is an immutable structured error; all With* methods return shallow copies.
type Error struct {
	kind        ErrorKind
	code        string
	grpcCode    string
	message     string
	hint        string
	cause       error
	violations  []FieldViolation
	status      int
	logLevel    slog.Level
	hasOverride bool
}

// ErrorMapper translates domain or third-party errors into structured errors.
type ErrorMapper func(err error) *Error

// NewError constructs an immutable structured Error for kind, code, and message.
func NewError(kind ErrorKind, code, message string) *Error {
	return &Error{kind: kind, code: cmp.Or(code, kind.DefaultCode()), message: message}
}

func (e *Error) update(fn func(*Error)) *Error {
	if e == nil {
		return nil
	}
	cp := *e
	cp.violations = slices.Clone(e.violations)
	if fn != nil {
		fn(&cp)
	}
	return &cp
}

// WithHint returns a copy of e with a client-safe remediation hint attached.
func (e *Error) WithHint(hint string) *Error { return e.update(func(c *Error) { c.hint = hint }) }

// WithCause returns a copy of e wrapping err as its underlying cause.
func (e *Error) WithCause(err error) *Error { return e.update(func(c *Error) { c.cause = err }) }

// WithCode returns a copy of e with its error code set (falling back to kind.DefaultCode when empty).
func (e *Error) WithCode(code string) *Error {
	return e.update(func(c *Error) { c.code = cmp.Or(code, c.kind.DefaultCode()) })
}

// WithViolations returns a copy of e carrying a defensive clone of vs.
func (e *Error) WithViolations(vs ...FieldViolation) *Error {
	return e.update(func(c *Error) { c.violations = slices.Clone(vs) })
}

func (e *Error) safe() Error {
	if e == nil {
		return Error{}
	}
	return *e
}

// Kind returns the error category of e, or KindUnknown if e is nil.
func (e *Error) Kind() ErrorKind { return e.safe().kind }

// Code returns the machine-readable error code of e.
func (e *Error) Code() string { return e.safe().code }

// Message returns the human-readable error message of e.
func (e *Error) Message() string { return e.safe().message }

// Hint returns the optional remediation hint of e.
func (e *Error) Hint() string { return e.safe().hint }

// Fields returns a defensive clone of the field violations attached to e.
func (e *Error) Fields() []FieldViolation { return slices.Clone(e.safe().violations) }

// Unwrap returns the underlying cause wrapped by e.
func (e *Error) Unwrap() error { return e.safe().cause }

// GRPCCode returns the canonical gRPC status code string for e.
func (e *Error) GRPCCode() string {
	if e != nil && e.grpcCode != "" {
		return e.grpcCode
	}
	return lookupKindMeta(e.Kind()).grpcCode
}

// HTTPStatus returns the HTTP status code mapped for e.
func (e *Error) HTTPStatus() int {
	if e != nil && e.hasOverride {
		return e.status
	}
	return lookupKindMeta(e.Kind()).httpStatus
}

// LogLevel returns the slog level configured for e.
func (e *Error) LogLevel() slog.Level {
	if e != nil && e.hasOverride {
		return e.logLevel
	}
	return lookupKindMeta(e.Kind()).logLevel
}

// Error formats e as "CODE: message" or "CODE" when message is empty.
func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	if e.message == "" {
		return e.code
	}
	return fmt.Sprintf("%s: %s", e.code, e.message)
}

func sanitize(ce *Error) (*Error, int) {
	if ce.hasOverride {
		return ce.update(nil), ce.status
	}
	meta := lookupKindMeta(ce.kind)
	if !meta.public {
		msg := internalErrorMessage
		if ce.kind == KindUnavailable {
			msg = "service unavailable"
		}
		return &Error{kind: ce.kind, code: meta.defaultCode, message: msg, cause: ce}, meta.httpStatus
	}
	cp := ce.update(nil)
	cp.code = cmp.Or(cp.code, meta.defaultCode)
	return cp, meta.httpStatus
}

// ResolveError maps err to a sanitized *Error and HTTP status with strict priority:
// *contract.Error -> ErrorMapper -> DeadlineExceeded/Canceled -> 500 internal server error.
func ResolveError(err error, mapper ErrorMapper) (*Error, int) {
	if err == nil {
		return nil, 0
	}
	if ce, ok := errors.AsType[*Error](err); ok && ce != nil {
		return sanitize(ce)
	}
	if mapper != nil {
		if mapped := mapper(err); mapped != nil {
			return sanitize(mapped)
		}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return &Error{
			kind: KindUnavailable, code: "GATEWAY_TIMEOUT", message: "gateway timeout",
			cause: err, status: http.StatusGatewayTimeout, logLevel: slog.LevelError, hasOverride: true,
		}, http.StatusGatewayTimeout
	}
	if errors.Is(err, context.Canceled) {
		return &Error{
			kind: KindUnknown, code: "REQUEST_CANCELED", grpcCode: "CANCELED", message: "request canceled",
			cause: err, status: 499, logLevel: slog.LevelInfo, hasOverride: true,
		}, 499
	}
	return &Error{
		kind: KindInternal, code: lookupKindMeta(KindInternal).defaultCode,
		message: internalErrorMessage, cause: err,
	}, http.StatusInternalServerError
}
