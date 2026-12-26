// Package core 提供 gGo 的微内核：应用生命周期、泛型契约路由、
// 启动期预编译绑定/校验与结构化错误体系。本包仅依赖 Go 标准库。
package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
)

// ErrorKind 是从 1 开始的错误类别枚举；0 保留为 KindUnknown，
// 使非法零值能在构造期即刻暴露（docs/architecture.md §3.1）。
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

// HTTPStatus 返回该类别对应的标准 HTTP 状态码映射（docs/design/01 §7）。
func (k ErrorKind) HTTPStatus() int {
	switch k {
	case KindInvalidArgument:
		return http.StatusBadRequest
	case KindUnauthenticated:
		return http.StatusUnauthorized
	case KindForbidden:
		return http.StatusForbidden
	case KindNotFound:
		return http.StatusNotFound
	case KindConflict:
		return http.StatusConflict
	case KindRateLimited:
		return http.StatusTooManyRequests
	case KindInternal:
		return http.StatusInternalServerError
	case KindUnavailable:
		return http.StatusServiceUnavailable
	default:
		return http.StatusInternalServerError
	}
}

// DefaultCode 返回未显式指定业务错误码时的默认外部码。
func (k ErrorKind) DefaultCode() string {
	switch k {
	case KindInvalidArgument:
		return "INVALID_ARGUMENT"
	case KindUnauthenticated:
		return "UNAUTHENTICATED"
	case KindForbidden:
		return "FORBIDDEN"
	case KindNotFound:
		return "NOT_FOUND"
	case KindConflict:
		return "CONFLICT"
	case KindRateLimited:
		return "RATE_LIMITED"
	case KindInternal:
		return "INTERNAL_ERROR"
	case KindUnavailable:
		return "SERVICE_UNAVAILABLE"
	default:
		return "INTERNAL_ERROR"
	}
}

// String 实现低基数的可读名称（用于日志与文档导出）。
func (k ErrorKind) String() string {
	switch k {
	case KindInvalidArgument:
		return "invalid_argument"
	case KindUnauthenticated:
		return "unauthenticated"
	case KindForbidden:
		return "forbidden"
	case KindNotFound:
		return "not_found"
	case KindConflict:
		return "conflict"
	case KindRateLimited:
		return "rate_limited"
	case KindInternal:
		return "internal"
	case KindUnavailable:
		return "unavailable"
	default:
		return "unknown"
	}
}

// logLevel 按类别决定统一收口时的日志级别：4xx 记 Info 不触发告警，
// 403/429 记 Warn，5xx 记 Error（docs/design/01 §7）。
func (k ErrorKind) logLevel() slog.Level {
	switch k {
	case KindForbidden, KindRateLimited:
		return slog.LevelWarn
	case KindInternal, KindUnavailable:
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// FieldViolation 描述单个字段的参数校验失败明细。
type FieldViolation struct {
	Field   string `json:"field"`
	Rule    string `json:"rule"`
	Message string `json:"message"`
}

// Error 是 gGo 的结构化错误：对外只序列化安全字段，
// 内部根因通过 Cause 支持完整 errors.Is/As/Unwrap 链路，但绝不写入响应。
type Error struct {
	Kind    ErrorKind        // 映射到标准 HTTP Status
	Code    string           // 稳定、机器可读的业务错误码，如 "ORDER_INSUFFICIENT_STOCK"
	Message string           // 安全可外显的错误描述
	Hint    string           // 可选：面向调用方/Agent 的可操作修复指引
	Fields  []FieldViolation // 字段级参数校验失败明细
	Cause   error            // 内部根因（仅写内部日志，绝不序列化到外部响应）
}

// NewError 构造结构化错误；kind 为零值时归入 KindInternal，code 为空时取类别默认码。
func NewError(kind ErrorKind, code, message string) *Error {
	if kind == KindUnknown {
		kind = KindInternal
	}
	if code == "" {
		code = kind.DefaultCode()
	}
	return &Error{Kind: kind, Code: code, Message: message}
}

func (e *Error) clone() *Error {
	cp := *e
	return &cp
}

// WithHint 附加面向调用方的修复指引（返回浅拷贝，不修改原实例）。
func (e *Error) WithHint(hint string) *Error {
	cp := e.clone()
	cp.Hint = hint
	return cp
}

// WithCause 附加内部根因（返回浅拷贝，不修改原实例）。根因只进内部日志，不进外部响应。
func (e *Error) WithCause(err error) *Error {
	cp := e.clone()
	cp.Cause = err
	return cp
}

// WithViolations 附加字段级校验失败明细（返回浅拷贝及独立切片，不修改原实例）。
func (e *Error) WithViolations(vs ...FieldViolation) *Error {
	cp := e.clone()
	cp.Fields = make([]FieldViolation, len(e.Fields)+len(vs))
	copy(cp.Fields, e.Fields)
	copy(cp.Fields[len(e.Fields):], vs)
	return cp
}

// Error 实现 error 接口；消息只含安全字段。
func (e *Error) Error() string {
	if e == nil {
		return "<nil>"
	}
	msg := e.Code + ": " + e.Message
	if len(e.Fields) > 0 {
		msg += fmt.Sprintf(" (%d field violations)", len(e.Fields))
	}
	return msg
}

// Unwrap 支持 errors.Is / errors.As 穿透到内部根因。
func (e *Error) Unwrap() error { return e.Cause }

// Invalidf 是 KindInvalidArgument 的格式化快捷构造器。
func Invalidf(format string, args ...any) *Error {
	return NewError(KindInvalidArgument, "", fmt.Sprintf(format, args...))
}
func NotFoundf(format string, args ...any) *Error {
	return NewError(KindNotFound, "", fmt.Sprintf(format, args...))
}
func Conflictf(format string, args ...any) *Error {
	return NewError(KindConflict, "", fmt.Sprintf(format, args...))
}
func Forbiddenf(format string, args ...any) *Error {
	return NewError(KindForbidden, "", fmt.Sprintf(format, args...))
}
func Unauthenticatedf(format string, args ...any) *Error {
	return NewError(KindUnauthenticated, "", fmt.Sprintf(format, args...))
}
func Unavailablef(format string, args ...any) *Error {
	return NewError(KindUnavailable, "", fmt.Sprintf(format, args...))
}

// AsError 从错误链中提取 *core.Error。
func AsError(err error) (*Error, bool) {
	var ge *Error
	ok := errors.As(err, &ge)
	return ge, ok
}

// resolveError 将任意 error 归一化为 (*Error, HTTP status)。
// 顺序：MaxBytesError → *Error（保留业务语义）→ context 取消/超时 → 自定义映射 → 兜底 Internal。
func resolveError(err error, mapper ErrorMapper) (*Error, int) {
	if err == nil {
		return NewError(KindInternal, "", "internal server error"), http.StatusInternalServerError
	}
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return NewError(KindInvalidArgument, "PAYLOAD_TOO_LARGE",
			"request body exceeds the configured size limit"), http.StatusRequestEntityTooLarge
	}
	var ge *Error
	if errors.As(err, &ge) && ge != nil {
		return ge, ge.Kind.HTTPStatus()
	}
	if errors.Is(err, context.Canceled) {
		return NewError(KindUnavailable, "REQUEST_CANCELED", "request canceled by client"), 499
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return NewError(KindUnavailable, "DEADLINE_EXCEEDED", "request deadline exceeded"), http.StatusGatewayTimeout
	}
	if mapper != nil {
		if mapped := mapper(err); mapped != nil {
			if mapped.Code == "" {
				mapped.Code = mapped.Kind.DefaultCode()
			}
			return mapped, mapped.Kind.HTTPStatus()
		}
	}
	// 普通错误兜底为 Internal：对外固定安全文案，内部日志记录完整 %w 链。
	return NewError(KindInternal, "INTERNAL_ERROR", "internal server error").WithCause(err),
		http.StatusInternalServerError
}

// errorWire 是标准 JSON 错误响应契约（docs/core-api-spec.md §1.5）。
type errorWire struct {
	Code      string           `json:"code"`
	Message   string           `json:"message"`
	Hint      string           `json:"hint,omitempty"`
	Fields    []FieldViolation `json:"fields,omitempty"`
	RequestID string           `json:"request_id,omitempty"`
	TraceID   string           `json:"trace_id,omitempty"`
}

type errorEnvelope struct {
	Error errorWire `json:"error"`
}
