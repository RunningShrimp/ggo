// Package domain holds the order aggregate, status machine, invariants, and
// sentinel errors with zero framework or infrastructure dependencies.
package domain

import (
	"errors"
	"math"
	"time"
)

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

// NewOrder constructs a validated pending order with checked cents multiplication.
func NewOrder(id, tenant, ownerID, sku string, qty int, unitCents int64, idemKey string, now, expiresAt time.Time) (*Order, error) {
	if id == "" || tenant == "" || ownerID == "" || sku == "" {
		return nil, ErrInvalidInput
	}
	if qty <= 0 || unitCents <= 0 {
		return nil, ErrInvalidInput
	}
	amount, err := CheckedTotalCents(unitCents, qty)
	if err != nil {
		return nil, err
	}
	return &Order{
		ID:             id,
		Tenant:         tenant,
		OwnerID:        ownerID,
		SKU:            sku,
		Quantity:       qty,
		UnitCents:      unitCents,
		AmountCents:    amount,
		Status:         StatusPending,
		IdempotencyKey: idemKey,
		ExpiresAt:      expiresAt,
		CreatedAt:      now,
	}, nil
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

// Cancel transitions a pending order to cancelled.
func (o *Order) Cancel() error {
	if o.Status != StatusPending {
		return ErrInvalidState
	}
	o.Status = StatusCancelled
	return nil
}
