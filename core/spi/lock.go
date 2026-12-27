package spi

import (
	"context"
	"time"
)

// Lease.Token is a monotonically increasing fencing token for the locked key.
type Lease interface {
	Token() uint64
	Renew(ctx context.Context) error
	Release(ctx context.Context) error
}
type Locker interface {
	Acquire(ctx context.Context, key string, ttl time.Duration) (Lease, bool, error)
}
