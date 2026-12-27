package order_test

import (
	"context"
	"github.com/RunningShrimp/ggo/kit/outbox"
	"testing"
	"time"
)

func TestOutboxRelayDrainsBeforeComponentCancellation(t *testing.T) {
	env := setupEnv(t, "local")
	worker, err := outbox.NewRelay(outbox.WithStore(env.mod.Repo.Outbox), outbox.WithPublisher(&capturePublisher{}), outbox.WithPollInterval(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	relay, err := worker.AsTransport("order-outbox-relay", 10*time.Second)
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
