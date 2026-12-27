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
	ds, explicit := sub.(spi.DeliverySubscriber)
	for _, name := range []string{"round-trip", "delivery"} {
		delivery := name == "delivery"
		if delivery && !explicit {
			return
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()
			subCtx, stop := context.WithCancel(ctx)
			defer stop()
			// Retry only non-durable publication, which has no readiness signal.
			var retry <-chan time.Time
			if delivery {
				msg.Topic += ".delivery"
				msg.ID, msg.IdempotencyKey = "second", "order-2"
				check(t, pub.Publish(ctx, msg))
			} else {
				tick := time.NewTicker(15 * time.Millisecond)
				defer tick.Stop()
				retry = tick.C
			}
			var attempts atomic.Int32
			result := make(chan error, 1)
			report := func(err error) error {
				select {
				case result <- err:
				case <-subCtx.Done():
				}
				return err
			}
			done := async(func() error {
				if !delivery {
					// ggo:allow GGO010 TestBroker receives only its own fixture on an isolated test topic.
					return sub.Subscribe(subCtx, msg.Topic, func(_ context.Context, m spi.Message) error { return report(compareMessage(m, msg, false)) })
				}
				return ds.SubscribeDelivery(subCtx, msg.Topic, func(ctx context.Context, d spi.Delivery) error {
					m := d.Message()
					if err := compareMessage(m, msg, true); err != nil {
						return report(err)
					}
					switch attempts.Add(1) {
					case 1:
						if err := d.Nack(ctx, true); err != nil {
							return report(err)
						}
						return nil
					case 2:
						return report(d.Ack(ctx))
					default:
						return report(errors.New("unexpected extra redelivery"))
					}
				}, spi.WithConsumerGroup("spitest"), spi.WithConcurrency(1), spi.WithPrefetch(1))
			})
			for {
				select {
				case err := <-done:
					t.Fatalf("subscription returned before cancellation: %v", err)
				case <-ctx.Done():
					t.Fatalf("missing message or redelivery, attempts=%d", attempts.Load())
				case <-retry:
					check(t, pub.Publish(ctx, msg))
				case err := <-result:
					stop()
					check(t, wait(t, ctx, done))
					check(t, err)
					if delivery && attempts.Load() != 2 {
						t.Fatalf("got %d deliveries, want exactly two", attempts.Load())
					}
					return
				}
			}
		})
	}
}

func compareMessage(got, want spi.Message, checkID bool) error {
	if checkID && got.ID != want.ID || got.Topic != want.Topic || got.Key != want.Key || got.IdempotencyKey != want.IdempotencyKey || got.TraceParent != want.TraceParent || got.Headers["X-Zone"] != "east" || !bytes.Equal(got.Payload, want.Payload) {
		return fmt.Errorf("message mismatch: got %+v, want %+v", got, want)
	}
	return nil
}
