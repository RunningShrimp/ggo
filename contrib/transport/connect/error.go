package connecttransport

import (
	"cmp"
	"encoding/json"
	"errors"

	"connectrpc.com/connect"
	"github.com/RunningShrimp/ggo/core/contract"
	"google.golang.org/protobuf/types/known/structpb"
)

func status(k contract.ErrorKind) connect.Code {
	switch k {
	case contract.KindInvalidArgument:
		return connect.CodeInvalidArgument
	case contract.KindUnauthenticated:
		return connect.CodeUnauthenticated
	case contract.KindForbidden:
		return connect.CodePermissionDenied
	case contract.KindNotFound:
		return connect.CodeNotFound
	case contract.KindConflict:
		return connect.CodeAlreadyExists
	case contract.KindRateLimited:
		return connect.CodeResourceExhausted
	case contract.KindUnavailable:
		return connect.CodeUnavailable
	default:
		return connect.CodeInternal
	}
}

// ToConnectError converts err into a sanitized *connect.Error.
func ToConnectError(err error, mapper contract.ErrorMapper) *connect.Error {
	if err == nil {
		return nil
	}
	if mapper == nil {
		if ce, hasCE := errors.AsType[*contract.Error](err); !hasCE || ce == nil {
			if connErr, ok := errors.AsType[*connect.Error](err); ok && connErr != nil {
				switch connErr.Code() {
				case connect.CodeInternal, connect.CodeUnknown, connect.CodeDataLoss:
					return connect.NewError(connect.CodeInternal, errors.New("internal server error"))
				case connect.CodeUnavailable:
					return connect.NewError(connect.CodeUnavailable, errors.New("service unavailable"))
				case connect.CodeDeadlineExceeded:
					return connect.NewError(connect.CodeDeadlineExceeded, errors.New("deadline exceeded"))
				case connect.CodeCanceled:
					return connect.NewError(connect.CodeCanceled, errors.New("request canceled"))
				case connect.CodeInvalidArgument, connect.CodeUnauthenticated, connect.CodePermissionDenied,
					connect.CodeNotFound, connect.CodeAlreadyExists, connect.CodeResourceExhausted,
					connect.CodeFailedPrecondition, connect.CodeAborted, connect.CodeOutOfRange,
					connect.CodeUnimplemented:
					// Only pass through a direct *connect.Error; wrapped downstream errors must be sanitized.
					if err == connErr { //nolint:errorlint // intentional pointer identity check to reject wrapped errors
						return connErr
					}
				}
			}
		}
	}
	e, st := contract.ResolveError(err, mapper)
	if st == 499 && e.Code() == "REQUEST_CANCELED" {
		return connect.NewError(connect.CodeCanceled, errors.New("request canceled"))
	}
	if st == 504 && e.Code() == "GATEWAY_TIMEOUT" {
		return connect.NewError(connect.CodeDeadlineExceeded, errors.New("deadline exceeded"))
	}
	if e.Kind() == contract.KindUnavailable {
		return connect.NewError(connect.CodeUnavailable, errors.New("service unavailable"))
	}
	if !e.Kind().Public() {
		return connect.NewError(connect.CodeInternal, errors.New("internal server error"))
	}
	out := connect.NewError(status(e.Kind()), errors.New(e.Message()))
	fields := []any{}
	for _, v := range e.Fields() {
		fields = append(fields, map[string]any{"field": v.Field, "rule": v.Rule, "message": v.Message})
	}
	s, detailErr := structpb.NewStruct(map[string]any{"code": e.Code(), "hint": e.Hint(), "fields": fields})
	if detailErr == nil {
		if d, x := connect.NewErrorDetail(s); x == nil {
			out.AddDetail(d)
		}
	}
	return out
}

// FromConnectError converts a Connect error into a *contract.Error with cause preserved.
func FromConnectError(err error) *contract.Error {
	if err == nil {
		return nil
	}
	var ce *connect.Error
	if errors.As(err, &ce) && ce != nil {
		switch ce.Code() {
		case connect.CodeDeadlineExceeded:
			return contract.NewError(contract.KindUnavailable, "GATEWAY_TIMEOUT",
				cmp.Or(ce.Message(), "deadline exceeded")).WithCause(err)
		case connect.CodeCanceled:
			return contract.NewError(contract.KindUnknown, "REQUEST_CANCELED",
				cmp.Or(ce.Message(), "request canceled")).WithCause(err)
		}
		kinds := []contract.ErrorKind{
			contract.KindInvalidArgument, contract.KindUnauthenticated, contract.KindForbidden,
			contract.KindNotFound, contract.KindConflict, contract.KindRateLimited, contract.KindUnavailable,
		}
		for _, k := range kinds {
			if status(k) != ce.Code() {
				continue
			}
			for _, d := range ce.Details() {
				value, _ := d.Value()
				st, ok := value.(*structpb.Struct)
				if !ok {
					continue
				}
				var info struct {
					Code, Hint string
					Fields     []contract.FieldViolation
				}
				raw, e := st.MarshalJSON()
				if e == nil && json.Unmarshal(raw, &info) == nil && info.Code != "" {
					return contract.NewError(k, info.Code, ce.Message()).
						WithHint(info.Hint).WithViolations(info.Fields...).WithCause(err)
				}
			}
			return contract.NewError(k, "", ce.Message()).WithCause(err)
		}
	}
	return contract.NewError(contract.KindInternal, "", "internal server error").WithCause(err)
}
