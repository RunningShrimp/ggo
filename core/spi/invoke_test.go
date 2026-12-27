package spi_test

import (
	"context"
	"errors"
	"testing"

	"github.com/RunningShrimp/ggo/core/spi"
)

func TestChainOrderAndError(t *testing.T) {
	var order string
	mw := func(mark string) spi.Middleware {
		return func(next spi.Invoker) spi.Invoker {
			return func(ctx context.Context, m *spi.CallMeta, in any) (any, error) {
				order += mark
				defer func() { order += mark }()
				return next(ctx, m, in)
			}
		}
	}
	stop := errors.New("stop")
	call := spi.Chain(func(context.Context, *spi.CallMeta, any) (any, error) { order += "h"; return nil, stop }, mw("1"), mw("2"))
	if _, err := call(t.Context(), &spi.CallMeta{}, nil); !errors.Is(err, stop) || order != "12h21" {
		t.Fatalf("order %s err %v", order, err)
	}
}
