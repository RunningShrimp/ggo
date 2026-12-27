package order_test

import (
	"context"
	"github.com/RunningShrimp/ggo/examples/internal/modules/order"
	"testing"
	"time"
)

func TestOutboxRelayDrainsBeforeComponentCancellation(t *testing.T) {
	env := setupEnv(t, "local")
	relay, err := order.NewOutboxRelay(order.WithRelayRepo(env.mod.Repo), order.WithRelayPublisher(&capturePublisher{}), order.WithRelayInterval(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- relay.Serve(ctx) }()
	drain, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer stop()
	if err = relay.Drain(drain); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		if err != nil || ctx.Err() != nil {
			t.Fatalf("serve %v, ctx %v", err, ctx.Err())
		}
	case <-drain.Done():
		t.Fatal(drain.Err())
	}
	if err = relay.Drain(drain); err != nil {
		t.Fatal(err)
	}
}
