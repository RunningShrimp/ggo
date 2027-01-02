package spitest_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

// Record the settlement sequence even when no integration broker is running.
type settlementProbe struct {
	msg     spi.Message
	once    sync.Once
	requeue bool
	result  string
}

func (d *settlementProbe) Message() spi.Message { return d.msg }

func (d *settlementProbe) Ack(ctx context.Context) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	d.once.Do(func() { d.result += "ack" })
	return nil
}

func (d *settlementProbe) Nack(ctx context.Context, requeue bool) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	d.once.Do(func() {
		d.requeue = requeue
		if requeue {
			d.result += "requeue,"
		} else {
			d.result += "drop"
		}
	})
	return nil
}

type scriptedBroker struct {
	mu     sync.Mutex
	queues map[string][]spi.Message
	notify chan struct{}
}

func newScriptedBroker() *scriptedBroker {
	return &scriptedBroker{
		queues: map[string][]spi.Message{},
		notify: make(chan struct{}),
	}
}

func (b *scriptedBroker) Publish(ctx context.Context, m spi.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	b.mu.Lock()
	b.queues[m.Topic] = append(b.queues[m.Topic], m)
	close(b.notify)
	b.notify = make(chan struct{})
	b.mu.Unlock()
	return nil
}

func (b *scriptedBroker) pop(topic string) (spi.Message, bool, <-chan struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	q := b.queues[topic]
	if len(q) == 0 {
		return spi.Message{}, false, b.notify
	}
	m := q[0]
	b.queues[topic] = q[1:]
	return m, true, nil
}

func (b *scriptedBroker) Subscribe(
	ctx context.Context,
	topic string,
	fn func(context.Context, spi.Message) error,
) error {
	for {
		m, ok, ch := b.pop(topic)
		if !ok {
			select {
			case <-ch:
			case <-ctx.Done():
				return nil
			}
			continue
		}
		if err := fn(ctx, m); err != nil {
			return err
		}
	}
}

func (b *scriptedBroker) SubscribeDelivery(
	ctx context.Context,
	topic string,
	fn func(context.Context, spi.Delivery) error,
	opts ...spi.SubscribeOption,
) error {
	o := spi.SubscribeOptions{Concurrency: 1, Prefetch: 16}
	for _, opt := range opts {
		if opt == nil {
			return errors.New("nil subscribe option")
		}
		if err := opt(&o); err != nil {
			return err
		}
	}
	if o.ConsumerGroup == "" {
		return errors.New("missing consumer group")
	}
	var wg sync.WaitGroup
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		errMu    sync.Mutex
		firstErr error
	)
	for range o.Concurrency {
		wg.Go(func() {
			defer func() {
				if r := recover(); r != nil {
					errMu.Lock()
					if firstErr == nil {
						firstErr = errors.New("broker worker panicked")
					}
					errMu.Unlock()
					cancel()
				}
			}()
			for runCtx.Err() == nil {
				msg, ok, ch := b.pop(topic)
				if !ok {
					select {
					case <-ch:
					case <-runCtx.Done():
						return
					}
					continue
				}
				for runCtx.Err() == nil {
					probe := &settlementProbe{msg: msg}
					if err := fn(runCtx, probe); err != nil {
						errMu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						errMu.Unlock()
						cancel()
						return
					}
					if !probe.requeue {
						break
					}
				}
			}
		})
	}
	wg.Wait()
	return firstErr
}

func TestBrokerChecksSettlement(t *testing.T) {
	b := newScriptedBroker()
	spitest.TestBroker(t, func(*testing.T) (spi.Publisher, spi.Subscriber) { return b, b })
}
