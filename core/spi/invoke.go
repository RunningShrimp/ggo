package spi

import (
	"context"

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
type Invoker func(ctx context.Context, meta *CallMeta, req any) (any, error)
type Middleware func(next Invoker) Invoker

// Chain applies the first registered middleware outermost, skipping nil entries.
func Chain(base Invoker, mws ...Middleware) Invoker {
	for i := len(mws) - 1; i >= 0; i-- {
		if mws[i] == nil {
			continue
		}
		base = mws[i](base)
	}
	return base
}
