package redislimit

import (
	"context"
	"sync"
	"testing"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

func TestLimiterSPI(t *testing.T) {
	factory := func(t *testing.T) *Limiter {
		var mu sync.Mutex
		used := make(map[string]int64)
		client := &fakeRedis{evalFn: func(ctx context.Context, _ string, keys []string, args ...any) (any, error) {
			mu.Lock()
			defer mu.Unlock()
			interval, burst := args[0].(int64), args[1].(int64)
			if used[keys[0]]+interval > burst {
				return []any{int64(0), interval}, nil
			}
			used[keys[0]] += interval
			return []any{int64(1), int64(0)}, ctx.Err()
		}}
		l, err := New(WithRate(1), WithBurst(2), withClient(client))
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	spitest.TestLimiter(t, func(t *testing.T) spi.Limiter { return factory(t) })
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component { return factory(t) })
}
