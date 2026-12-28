package spi

import (
	"context"
	"errors"

	"github.com/RunningShrimp/ggo/core/contract"
)

// CallMeta identifies a call by its route pattern, full method, topic or job type.
type CallMeta struct {
	Transport, Operation        string
	Metadata                    map[string]string
	Principal                   contract.Principal
	HasPrincipal                bool
	IdempotencyKey, TraceParent string
}

// Invoker executes a transport-agnostic operation call.
type Invoker func(ctx context.Context, meta *CallMeta, req any) (any, error)

// Middleware wraps an Invoker.
type Middleware func(next Invoker) Invoker

// Chain applies the first registered middleware outermost, skipping nil entries
// and nil wrapped invokers. A nil base yields an invoker returning an error.
func Chain(base Invoker, mws ...Middleware) Invoker {
	if base == nil {
		return func(context.Context, *CallMeta, any) (any, error) {
			return nil, errors.New("spi: nil invoker")
		}
	}
	for i := len(mws) - 1; i >= 0; i-- {
		if mws[i] == nil {
			continue
		}
		if wrapped := mws[i](base); wrapped != nil {
			base = wrapped
		}
	}
	return base
}
