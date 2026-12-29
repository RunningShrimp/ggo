package spi

import (
	"context"
	"time"
)

// Lease provides a monotonically increasing fencing token for the locked key.
// Lost closes if ownership is lost prior to Release and stays open on clean
// Release; implementations that do not monitor loss may return nil.
type Lease interface {
	Token() uint64
	Renew(ctx context.Context) error
	Release(ctx context.Context) error
	Lost() <-chan struct{}
}

// Locker acquires exclusive distributed leases.
type Locker interface {
	Acquire(ctx context.Context, key string, ttl time.Duration) (Lease, bool, error)
}
