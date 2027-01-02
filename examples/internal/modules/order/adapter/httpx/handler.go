// Package httpxadapter exposes order/app.Service over core/httpx with explicit
// AuthPolicy, ErrorMapper, and ErrorSpec declarations.
package httpxadapter

import (
	"context"
	"errors"
	"net/http"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/app"
	ordercontract "github.com/RunningShrimp/ggo/examples/internal/modules/order/contract"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order/domain"
)

// Stable HTTP/gRPC error codes mapped from domain sentinel errors.
const (
	CodeNotFound            = "ORDER_NOT_FOUND"
	CodeForbidden           = "ORDER_FORBIDDEN"
	CodeInvalidState        = "ORDER_STATE_INVALID"
	CodeUnknownSKU          = "ORDER_UNKNOWN_SKU"
	CodeOutOfStock          = "ORDER_OUT_OF_STOCK"
	CodeExpired             = "ORDER_EXPIRED"
	CodeAmountOverflow      = "ORDER_AMOUNT_OVERFLOW"
	CodeInvalidInput        = "ORDER_INVALID_INPUT"
	CodeIdempotencyConflict = "ORDER_IDEMPOTENCY_CONFLICT"
)

// ErrorMapper translates order domain sentinel errors into structured contract.Error values.
func ErrorMapper(err error) *contract.Error {
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return contract.NewError(contract.KindNotFound, CodeNotFound, err.Error())
	case errors.Is(err, domain.ErrForbidden):
		return contract.NewError(contract.KindForbidden, CodeForbidden, err.Error())
	case errors.Is(err, domain.ErrInvalidState):
		return contract.NewError(contract.KindConflict, CodeInvalidState, err.Error())
	case errors.Is(err, domain.ErrUnknownSKU):
		return contract.NewError(contract.KindInvalidArgument, CodeUnknownSKU, err.Error())
	case errors.Is(err, domain.ErrOutOfStock):
		return contract.NewError(contract.KindConflict, CodeOutOfStock, err.Error())
	case errors.Is(err, domain.ErrExpired):
		return contract.NewError(contract.KindConflict, CodeExpired, err.Error())
	case errors.Is(err, domain.ErrAmountOverflow):
		return contract.NewError(contract.KindInvalidArgument, CodeAmountOverflow, err.Error())
	case errors.Is(err, domain.ErrIdempotencyConflict):
		return contract.NewError(contract.KindConflict, CodeIdempotencyConflict, err.Error())
	case errors.Is(err, domain.ErrInvalidInput):
		return contract.NewError(contract.KindInvalidArgument, CodeInvalidInput, err.Error())
	default:
		return nil
	}
}

// CreateReq is the HTTP request DTO for POST /v1/orders.
type CreateReq struct {
	SKU            string `json:"sku" validate:"required,min=1,max=64"`
	Quantity       int    `json:"quantity" validate:"required,min=1"`
	IdempotencyKey string `json:"-" header:"Idempotency-Key"`
}

// ActionReq identifies an order by path parameter.
type ActionReq struct {
	ID string `path:"id" validate:"required"`
}

// Handler mounts order/app.Service routes on a core/httpx.Server.
type Handler struct {
	svc *app.Service
}

// New constructs an HTTP adapter for svc.
func New(svc *app.Service) *Handler { return &Handler{svc: svc} }

// Routes registers all order HTTP endpoints with explicit auth policies and ErrorSpecs.
func (h *Handler) Routes(s *httpx.Server) {
	v1 := s.Group("/v1")
	httpx.Post(v1, "/orders", h.create,
		httpx.RequirePerm("order:create"),
		httpx.SuccessStatus(http.StatusCreated),
		httpx.Errors(
			contract.ErrorSpec{Status: http.StatusBadRequest, Code: CodeUnknownSKU, Description: "unknown SKU"},
			contract.ErrorSpec{Status: http.StatusBadRequest, Code: CodeAmountOverflow, Description: "amount cents overflow"},
			contract.ErrorSpec{Status: http.StatusConflict, Code: CodeOutOfStock, Description: "insufficient stock"},
			contract.ErrorSpec{
				Status:      http.StatusConflict,
				Code:        CodeIdempotencyConflict,
				Description: "idempotency key reused with different payload",
			},
		),
	)
	httpx.Get(v1, "/orders/{id}", h.get,
		httpx.RequireAuth(),
		httpx.Errors(
			contract.ErrorSpec{Status: http.StatusNotFound, Code: CodeNotFound, Description: "order not found"},
			contract.ErrorSpec{Status: http.StatusForbidden, Code: CodeForbidden, Description: "order belongs to another owner"},
		),
	)
	httpx.Post(v1, "/orders/{id}/pay", h.pay,
		httpx.RequirePerm("order:pay"),
		httpx.Errors(
			contract.ErrorSpec{Status: http.StatusNotFound, Code: CodeNotFound, Description: "order not found"},
			contract.ErrorSpec{Status: http.StatusForbidden, Code: CodeForbidden, Description: "order belongs to another owner"},
			contract.ErrorSpec{Status: http.StatusConflict, Code: CodeExpired, Description: "order expired"},
			contract.ErrorSpec{Status: http.StatusConflict, Code: CodeInvalidState, Description: "order not pending"},
		),
	)
	httpx.Post(v1, "/orders/{id}/cancel", h.cancel,
		httpx.RequirePerm("order:cancel"),
		httpx.Errors(
			contract.ErrorSpec{Status: http.StatusNotFound, Code: CodeNotFound, Description: "order not found"},
			contract.ErrorSpec{Status: http.StatusForbidden, Code: CodeForbidden, Description: "order belongs to another owner"},
			contract.ErrorSpec{Status: http.StatusConflict, Code: CodeExpired, Description: "order expired"},
			contract.ErrorSpec{Status: http.StatusConflict, Code: CodeInvalidState, Description: "order not pending"},
		),
	)
}

func actorFrom(ctx context.Context) app.Actor {
	p, _ := contract.PrincipalFromContext(ctx)
	return app.Actor{
		Subject: p.Subject,
		Tenant:  p.Tenant,
		IsAdmin: p.HasPerm("order:admin"),
	}
}

func toSummary(o *domain.Order) ordercontract.OrderSummary {
	return ordercontract.OrderSummary{
		ID:          o.ID,
		Tenant:      o.Tenant,
		OwnerID:     o.OwnerID,
		SKU:         o.SKU,
		Quantity:    o.Quantity,
		UnitCents:   o.UnitCents,
		AmountCents: o.AmountCents,
		Status:      string(o.Status),
		ExpiresAt:   o.ExpiresAt,
		CreatedAt:   o.CreatedAt,
	}
}

func (h *Handler) create(ctx context.Context, req CreateReq) (ordercontract.OrderSummary, error) {
	o, err := h.svc.Create(ctx, app.CreateCommand{
		Actor:          actorFrom(ctx),
		SKU:            req.SKU,
		Quantity:       req.Quantity,
		IdempotencyKey: req.IdempotencyKey,
	})
	if err != nil {
		return ordercontract.OrderSummary{}, err
	}
	return toSummary(o), nil
}

func (h *Handler) get(ctx context.Context, req ActionReq) (ordercontract.OrderSummary, error) {
	o, err := h.svc.Get(ctx, app.ActionCommand{Actor: actorFrom(ctx), OrderID: req.ID})
	if err != nil {
		return ordercontract.OrderSummary{}, err
	}
	return toSummary(o), nil
}

func (h *Handler) pay(ctx context.Context, req ActionReq) (ordercontract.OrderSummary, error) {
	o, err := h.svc.Pay(ctx, app.ActionCommand{Actor: actorFrom(ctx), OrderID: req.ID})
	if err != nil {
		return ordercontract.OrderSummary{}, err
	}
	return toSummary(o), nil
}

func (h *Handler) cancel(ctx context.Context, req ActionReq) (ordercontract.OrderSummary, error) {
	o, err := h.svc.Cancel(ctx, app.ActionCommand{Actor: actorFrom(ctx), OrderID: req.ID})
	if err != nil {
		return ordercontract.OrderSummary{}, err
	}
	return toSummary(o), nil
}
