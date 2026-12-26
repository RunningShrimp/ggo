package domain

import (
	"context"
	"time"
)

// Quote carries unit price in cents and available stock for a SKU.
type Quote struct {
	SKU       string
	UnitCents int64
	Stock     int
}

// OutboxEvent is persisted transactionally alongside aggregate mutations.
type OutboxEvent struct {
	ID             string
	AggregateID    string
	Tenant         string
	Topic          string
	IdempotencyKey string
	Payload        []byte
	CreatedAt      time.Time
}

// OrderRepo defines the minimal write/read port required by the order app layer.
type OrderRepo interface {
	FindByID(ctx context.Context, tenant, id string) (*Order, error)
	FindByIdempotencyKey(ctx context.Context, tenant, key string) (*Order, error)
	Create(ctx context.Context, o *Order) error
	TransitionStatus(ctx context.Context, tenant, id string, from, to Status) (bool, error)
}

// PricingPort resolves SKU pricing and stock (in-process monolith or remote service).
type PricingPort interface {
	Quote(ctx context.Context, tenant, sku string, qty int) (Quote, error)
}

// OutboxWriter records domain events within the caller's active transaction.
type OutboxWriter interface {
	Write(ctx context.Context, evt OutboxEvent) error
}
