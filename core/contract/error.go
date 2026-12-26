// Package contract defines transport-agnostic error, principal, and auth contracts.
package contract

import (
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
	httpStatus  int
	grpcCode    string
	defaultCode string
	name        string
	logLevel    slog.Level
	public      bool
}

var kindTable = [9]kindMeta{
	KindUnknown:         {http.StatusInternalServerError, "UNKNOWN", "INTERNAL_ERROR", "unknown", slog.LevelError, false},
	KindInvalidArgument: {http.StatusBadRequest, "INVALID_ARGUMENT", "INVALID_ARGUMENT", "invalid_argument", slog.LevelInfo, true},
	KindUnauthenticated: {http.StatusUnauthorized, "UNAUTHENTICATED", "UNAUTHENTICATED", "unauthenticated", slog.LevelInfo, true},
	KindForbidden:       {http.StatusForbidden, "PERMISSION_DENIED", "FORBIDDEN", "forbidden", slog.LevelWarn, true},
	KindNotFound:        {http.StatusNotFound, "NOT_FOUND", "NOT_FOUND", "not_found", slog.LevelInfo, true},
	KindConflict:        {http.StatusConflict, "ALREADY_EXISTS", "CONFLICT", "conflict", slog.LevelInfo, true},
	KindRateLimited:     {http.StatusTooManyRequests, "RESOURCE_EXHAUSTED", "RATE_LIMITED", "rate_limited", slog.LevelWarn, true},
	KindInternal:        {http.StatusInternalServerError, "INTERNAL", "INTERNAL_ERROR", "internal", slog.LevelError, false},
	KindUnavailable:     {http.StatusServiceUnavailable, "UNAVAILABLE", "SERVICE_UNAVAILABLE", "unavailable", slog.LevelError, true},
}

func lookupKindMeta(k ErrorKind) kindMeta {
	if int(k) < len(kindTable) {
		return kindTable[k]
	}
	return kindTable[KindUnknown]
}

func (k ErrorKind) HTTPStatus() int      { return lookupKindMeta(k).httpStatus }
func (k ErrorKind) GRPCCode() string     { return lookupKindMeta(k).grpcCode }
func (k ErrorKind) DefaultCode() string  { return lookupKindMeta(k).defaultCode }
func (k ErrorKind) LogLevel() slog.Level { return lookupKindMeta(k).logLevel }
func (k ErrorKind) Public() bool         { return lookupKindMeta(k).public }
func (k ErrorKind) String() string       { return lookupKindMeta(k).name }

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

func NewError(kind ErrorKind, code, message string) *Error {
	if code == "" {
		code = lookupKindMeta(kind).defaultCode
	}
	return &Error{kind: kind, code: code, message: message}
}

func (e *Error) clone() *Error {
	if e == nil {
		return nil
	}
	cp := *e
	cp.violations = slices.Clone(e.violations)
	return &cp
}

func (e *Error) WithHint(hint string) *Error {
	if cp := e.clone(); cp != nil {
		cp.hint = hint
		return cp
	}
	return nil
}

func (e *Error) WithCause(err error) *Error {
	if cp := e.clone(); cp != nil {
		cp.cause = err
		return cp
	}
	return nil
}

func (e *Error) WithCode(code string) *Error {
	if cp := e.clone(); cp != nil {
		cp.code = code
		return cp
	}
	return nil
}

func (e *Error) WithViolations(vs ...FieldViolation) *Error {
	if cp := e.clone(); cp != nil {
		cp.violations = slices.Clone(vs)
		return cp
	}
	return nil
}

func (e *Error) Kind() ErrorKind          { return e.kind }
func (e *Error) Code() string             { return e.code }
func (e *Error) Message() string          { return e.message }
func (e *Error) Hint() string             { return e.hint }
func (e *Error) Fields() []FieldViolation { return slices.Clone(e.violations) }
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

func (e *Error) HTTPStatus() int {
	if e.hasOverride {
		return e.status
	}
	return lookupKindMeta(e.kind).httpStatus
}

func (e *Error) LogLevel() slog.Level {
	if e.hasOverride {
		return e.logLevel
	}
	return lookupKindMeta(e.kind).logLevel
}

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
		return ce.clone(), ce.status
	}
	meta := lookupKindMeta(ce.kind)
	if !meta.public {
		return &Error{kind: ce.kind, code: meta.defaultCode, message: internalErrorMessage, cause: ce}, meta.httpStatus
	}
	cp := ce.clone()
	if cp.code == "" {
		cp.code = meta.defaultCode
	}
	return cp, meta.httpStatus
}

// ResolveError maps err to a sanitized *Error and HTTP status with strict priority:
// *contract.Error -> ErrorMapper -> DeadlineExceeded/Canceled -> 500 internal server error.
func ResolveError(err error, mapper ErrorMapper) (*Error, int) {
	if err == nil {
		return nil, 0
	}
	var ce *Error
	if errors.As(err, &ce) {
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
			kind: KindUnknown, code: "REQUEST_CANCELED", message: "request canceled",
			cause: err, status: 499, logLevel: slog.LevelInfo, hasOverride: true,
		}, 499
	}
	return &Error{
		kind: KindInternal, code: lookupKindMeta(KindInternal).defaultCode,
		message: internalErrorMessage, cause: err,
	}, http.StatusInternalServerError
}
