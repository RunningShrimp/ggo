// Package domain holds the order aggregate, status machine, invariants, and
// sentinel errors with zero framework or infrastructure dependencies.
package domain

import (
	"errors"
	"math"
	"strings"
	"time"
)

// MaxSKULength bounds SKU length consistently across domain and application layers.
const MaxSKULength = 64

// Status represents the lifecycle state of an order.
type Status string

const (
	StatusPending   Status = "pending"
	StatusPaid      Status = "paid"
	StatusCancelled Status = "cancelled"
	StatusExpired   Status = "expired"
)

// Domain sentinel errors mapped at transport boundaries (httpx/grpcx).
var (
	ErrNotFound            = errors.New("order: not found")
	ErrForbidden           = errors.New("order: forbidden")
	ErrInvalidState        = errors.New("order: invalid state transition")
	ErrUnknownSKU          = errors.New("order: unknown sku")
	ErrOutOfStock          = errors.New("order: out of stock")
	ErrExpired             = errors.New("order: expired")
	ErrAmountOverflow      = errors.New("order: amount cents overflow")
	ErrInvalidInput        = errors.New("order: invalid input")
	ErrIdempotencyConflict = errors.New("order: idempotency key conflict")
)

// Order is the write-side aggregate enforcing tenant, money, and state invariants.
type Order struct {
	ID             string
	Tenant         string
	OwnerID        string
	SKU            string
	Quantity       int
	UnitCents      int64
	AmountCents    int64
	Status         Status
	IdempotencyKey string
	ExpiresAt      time.Time
	CreatedAt      time.Time
}

// OrderOption configures NewOrder construction (GGO008).
type OrderOption func(*Order) error

func WithID(v string) OrderOption { return func(o *Order) error { o.ID = v; return nil } }
func WithTenant(v string) OrderOption {
	return func(o *Order) error { o.Tenant = v; return nil }
}
func WithOwnerID(v string) OrderOption {
	return func(o *Order) error { o.OwnerID = v; return nil }
}
func WithSKU(v string) OrderOption { return func(o *Order) error { o.SKU = v; return nil } }
func WithQuantity(v int) OrderOption {
	return func(o *Order) error { o.Quantity = v; return nil }
}
func WithUnitCents(v int64) OrderOption {
	return func(o *Order) error { o.UnitCents = v; return nil }
}
func WithIdempotencyKey(v string) OrderOption {
	return func(o *Order) error { o.IdempotencyKey = v; return nil }
}
func WithTimestamps(now, expiresAt time.Time) OrderOption {
	return func(o *Order) error { o.CreatedAt, o.ExpiresAt = now, expiresAt; return nil }
}

// NewOrder constructs a validated pending order with checked cents multiplication.
func NewOrder(opts ...OrderOption) (*Order, error) {
	o := &Order{Status: StatusPending}
	for _, opt := range opts {
		if opt == nil {
			return nil, ErrInvalidInput
		}
		if err := opt(o); err != nil {
			return nil, err
		}
	}
	if o.ID == "" || o.Tenant == "" || o.OwnerID == "" || strings.TrimSpace(o.SKU) == "" || len(o.SKU) > MaxSKULength {
		return nil, ErrInvalidInput
	}
	if o.Quantity <= 0 || o.UnitCents <= 0 {
		return nil, ErrInvalidInput
	}
	amount, err := CheckedTotalCents(o.UnitCents, o.Quantity)
	if err != nil {
		return nil, err
	}
	o.AmountCents = amount
	return o, nil
}

// CheckedTotalCents computes unitCents * qty while rejecting int64 overflow.
func CheckedTotalCents(unitCents int64, qty int) (int64, error) {
	if unitCents <= 0 || qty <= 0 {
		return 0, ErrInvalidInput
	}
	q := int64(qty)
	if unitCents > math.MaxInt64/q {
		return 0, ErrAmountOverflow
	}
	return unitCents * q, nil
}

// IsExpired reports whether the order deadline has elapsed at now.
func (o *Order) IsExpired(now time.Time) bool {
	return !o.ExpiresAt.IsZero() && !now.Before(o.ExpiresAt)
}

// Pay transitions a pending, non-expired order to paid.
func (o *Order) Pay(now time.Time) error {
	if o.Status != StatusPending {
		return ErrInvalidState
	}
	if o.IsExpired(now) {
		o.Status = StatusExpired
		return ErrExpired
	}
	o.Status = StatusPaid
	return nil
}

// Cancel transitions a pending, non-expired order to cancelled.
func (o *Order) Cancel(now time.Time) error {
	if o.Status != StatusPending {
		return ErrInvalidState
	}
	if o.IsExpired(now) {
		o.Status = StatusExpired
		return ErrExpired
	}
	o.Status = StatusCancelled
	return nil
}
