// Package contract is the sole public cross-module API for the order module.
package contract

import (
	"context"
	"time"
)

// OrderSummary is the read-only cross-module DTO exposed to peer modules.
type OrderSummary struct {
	ID          string    `json:"id"`
	Tenant      string    `json:"tenant"`
	OwnerID     string    `json:"owner_id"`
	SKU         string    `json:"sku"`
	Quantity    int       `json:"quantity"`
	UnitCents   int64     `json:"unit_cents"`
	AmountCents int64     `json:"amount_cents"`
	Status      string    `json:"status"`
	ExpiresAt   time.Time `json:"expires_at"`
	CreatedAt   time.Time `json:"created_at"`
}

// OrderReader is the cross-module read interface guarded by GGO001.
type OrderReader interface {
	GetSummary(ctx context.Context, tenant, id string) (OrderSummary, error)
}
