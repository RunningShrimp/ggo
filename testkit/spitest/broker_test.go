package spitest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

// Record the settlement sequence even when no integration broker is running.
type settlementProbe struct {
	msg    spi.Message
	result string
}

func (d *settlementProbe) Message() spi.Message          { return d.msg }
func (d *settlementProbe) Ack(ctx context.Context) error { d.result += "ack"; return ctx.Err() }
func (d *settlementProbe) Nack(ctx context.Context, requeue bool) error {
	if !requeue {
		return errors.New("redelivery not requested")
	}
	d.result += "requeue,"
	return ctx.Err()
}

type scriptedBroker struct {
	queue chan spi.Message
}

func (b *scriptedBroker) Publish(ctx context.Context, m spi.Message) error {
	select {
	case b.queue <- m:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
func (b *scriptedBroker) Subscribe(ctx context.Context, topic string, fn func(context.Context, spi.Message) error) error {
	for {
		select {
		case m := <-b.queue:
			if m.Topic != topic {
				return errors.New("unexpected topic")
			}
			if err := fn(ctx, m); err != nil {
				return err
			}
		case <-ctx.Done():
			return nil
		}
	}
}
func (b *scriptedBroker) SubscribeDelivery(ctx context.Context, topic string, fn func(context.Context, spi.Delivery) error, opts ...spi.SubscribeOption) error {
	var o spi.SubscribeOptions
	for _, opt := range opts {
		if err := opt(&o); err != nil {
			return err
		}
	}
	if o.ConsumerGroup == "" {
		return errors.New("missing consumer group")
	}
	for {
		select {
		case msg := <-b.queue:
			if msg.Topic != topic {
				continue
			}
			probe := &settlementProbe{msg: msg}
			for range 2 {
				if err := fn(ctx, probe); err != nil {
					return err
				}
			}
			if probe.result != "requeue,ack" {
				return errors.New("expected Nack(requeue=true), then Ack")
			}
			<-ctx.Done()
			return nil
		case <-ctx.Done():
			return nil
		}
	}
}
func TestBrokerChecksSettlement(t *testing.T) {
	b := &scriptedBroker{queue: make(chan spi.Message, 2)}
	spitest.TestBroker(t, func(*testing.T) (spi.Publisher, spi.Subscriber) { return b, b })
}
