package spitest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
)

// TestBroker expects isolated topics ggo.spitest and ggo.spitest.delivery.
// Explicit-ack adapters must retain a delivery until a consumer settles it.
func TestBroker(t *testing.T, factory func(t *testing.T) (spi.Publisher, spi.Subscriber)) {
	t.Helper()
	pub, sub := factory(t)
	msg := spi.Message{
		Topic: "ggo.spitest", ID: "first", Key: "orders", IdempotencyKey: "order-1",
		TraceParent: "00-1234567890abcdef1234567890abcdef-1234567890abcdef-01",
		Headers:     map[string]string{"X-Zone": "east"}, Payload: []byte("created"),
	}
	t.Run("round-trip", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), timeout)
		defer cancel()
		subCtx, stop := context.WithCancel(ctx)
		defer stop()
		got := make(chan spi.Message, 1)
		done := async(func() error {
			// ggo:allow GGO010 TestBroker receives only its own fixture on an isolated test topic.
			return sub.Subscribe(subCtx, msg.Topic, func(_ context.Context, m spi.Message) error {
				select {
				case got <- m:
				case <-subCtx.Done():
				}
				return nil
			})
		})
		// A non-durable subscription has no readiness signal. Retry only until
		// the first receipt. Never retry publication in the redelivery test.
		tick := time.NewTicker(15 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case err := <-done:
				t.Fatalf("subscription returned before cancellation: %v", err)
			case <-ctx.Done():
				t.Fatal("no message received")
			case <-tick.C:
				check(t, pub.Publish(ctx, msg))
			case m := <-got:
				stop()
				check(t, wait(t, ctx, done))
				check(t, compareMessage(m, msg))
				return
			}
		}
	})
	if ds, ok := sub.(spi.DeliverySubscriber); ok {
		t.Run("delivery", func(t *testing.T) {
			msg.Topic += ".delivery"
			msg.ID, msg.IdempotencyKey = "second", "order-2"
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			check(t, pub.Publish(ctx, msg))
			subCtx, stop := context.WithCancel(ctx)
			defer stop()
			var attempts atomic.Int32
			settled := make(chan error, 1)
			done := async(func() error {
				return ds.SubscribeDelivery(subCtx, msg.Topic, func(ctx context.Context, d spi.Delivery) error {
					m := d.Message()
					err := compareMessage(m, msg)
					n := attempts.Add(1)
					switch {
					case err != nil:
					case m.ID != msg.ID:
						err = errors.New("delivery ID changed")
					case n == 1:
						if err = d.Nack(ctx, true); err == nil {
							return nil
						}
					case n == 2:
						err = d.Ack(ctx)
					default:
						err = errors.New("unexpected extra redelivery")
					}
					select {
					case settled <- err:
					case <-subCtx.Done():
					}
					return err
				}, spi.WithConsumerGroup("spitest"), spi.WithConcurrency(1), spi.WithPrefetch(1))
			})
			select {
			case err := <-done:
				t.Fatalf("delivery subscription returned before cancellation: %v", err)
			case <-ctx.Done():
				t.Fatalf("missing delivery or redelivery, attempts=%d", attempts.Load())
			case err := <-settled:
				stop()
				check(t, wait(t, ctx, done))
				check(t, err)
				if attempts.Load() != 2 {
					t.Fatalf("got %d deliveries, want exactly two", attempts.Load())
				}
			}
		})
	}
}

func compareMessage(got, want spi.Message) error {
	if got.Topic != want.Topic || got.Key != want.Key || got.IdempotencyKey != want.IdempotencyKey || got.TraceParent != want.TraceParent || got.Headers["X-Zone"] != "east" || !bytes.Equal(got.Payload, want.Payload) {
		return fmt.Errorf("message mismatch: got %+v, want %+v", got, want)
	}
	return nil
}
