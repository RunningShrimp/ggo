package natsbroker

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

type jetStreamConfig struct {
	name       string
	subjects   []string
	maxDeliver int
}

// JetStreamOption configures JetStream stream binding and delivery policy.
type JetStreamOption func(*jetStreamConfig) error

func validJSName(s string) bool {
	return s != "" && !strings.ContainsAny(s, ".*/\\> \t\r\n")
}

// WithJetStream enables persistence, durable consumers and explicit delivery.
func WithJetStream(opts ...JetStreamOption) Option {
	return func(c *config) error {
		cfg := &jetStreamConfig{maxDeliver: 5}
		if err := contract.ApplyOptions(cfg, opts, "natsbroker: nil JetStream option"); err != nil {
			return err
		}
		if cfg.name == "" {
			return errors.New("natsbroker: JetStream requires a stream")
		}
		c.stream = cfg
		return nil
	}
}

// WithStream binds an existing stream, or creates file storage for the supplied subjects.
func WithStream(name string, subjects ...string) JetStreamOption {
	return func(c *jetStreamConfig) error {
		if !validJSName(name) {
			return errors.New("natsbroker: invalid stream name")
		}
		for _, s := range subjects {
			if s == "" || strings.ContainsAny(s, " \t\r\n") {
				return errors.New("natsbroker: invalid stream subject")
			}
		}
		c.name, c.subjects = name, slices.Clone(subjects)
		return nil
	}
}

// WithMaxDeliver limits delivery attempts per message, including the first (default 5).
func WithMaxDeliver(n int) JetStreamOption {
	return func(c *jetStreamConfig) error {
		if n < 1 {
			return errors.New("natsbroker: MaxDeliver must be positive")
		}
		c.maxDeliver = n
		return nil
	}
}

func (c *jetStreamConfig) open(ctx context.Context, nc *nats.Conn) (jetstream.JetStream, error) {
	js, err := jetstream.New(nc)
	if err != nil {
		return nil, err
	}
	if len(c.subjects) == 0 {
		_, err = js.Stream(ctx, c.name)
	} else {
		// CreateStream is idempotent on identical config; never overwrite external retention policies.
		streamCfg := jetstream.StreamConfig{
			Name:     c.name,
			Subjects: c.subjects,
			Storage:  jetstream.FileStorage,
			MaxBytes: 1 << 30,
			Discard:  jetstream.DiscardNew,
		}
		_, err = js.CreateStream(ctx, streamCfg)
	}
	return js, err
}

// Conn returns the broker-owned native handle while connected.
func (b *Broker) Conn() *nats.Conn {
	b.mu.Lock()
	defer b.mu.Unlock()
	a, _ := b.conn.(natsConnAdapter)
	if b.draining || b.closed || a.nc == nil || !a.nc.IsConnected() {
		return nil
	}
	return a.nc
}

// JetStream returns the native client after successful stream initialization.
func (b *Broker) JetStream() jetstream.JetStream {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.draining || b.closed {
		return nil
	}
	return b.js
}

type jsDelivery struct {
	b       *Broker
	msg     spi.Message
	raw     jetstream.Msg
	mu      sync.Mutex
	settled bool
}

// Message returns the decoded JetStream message.
func (d *jsDelivery) Message() spi.Message { return d.msg }

// Ack acknowledges the JetStream message.
func (d *jsDelivery) Ack(ctx context.Context) error { return d.settle(ctx, nil, d.raw.Ack) }

// Nack negatively acknowledges the message, dead-lettering before Term when requeue is false.
func (d *jsDelivery) Nack(ctx context.Context, requeue bool) error {
	if requeue {
		return d.settle(ctx, nil, d.raw.Nak)
	}
	if d.b != nil && d.b.js != nil && d.b.cfg.dlqTopic != "" && d.b.cfg.dlqTopic != d.msg.Topic {
		return d.settle(ctx, nil, func() error {
			if _, err := d.b.js.PublishMsg(ctx, d.b.deadLetter(d.msg, errors.New("natsbroker: message rejected"))); err != nil {
				return err
			}
			return d.raw.Term()
		})
	}
	return d.settle(ctx, nil, d.raw.Term)
}

func (d *jsDelivery) settle(ctx context.Context, alreadySettled error, action func() error) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.settled {
		return alreadySettled
	}
	if err := action(); err != nil {
		return err
	}
	d.settled = true
	return nil
}

// SubscribeDelivery leaves successful settlement to fn. A handler error or panic
// triggers the same bounded retry or dead-letter policy as Subscribe.
func (b *Broker) SubscribeDelivery(
	ctx context.Context,
	topic string,
	fn func(context.Context, spi.Delivery) error,
	opts ...spi.SubscribeOption,
) error {
	if fn == nil || topic == "" || b.cfg.stream == nil {
		return errors.New("natsbroker: explicit delivery requires JetStream, topic and handler")
	}
	inv := func(ctx context.Context, _ *spi.CallMeta, v any) (any, error) {
		return nil, fn(ctx, v.(spi.Delivery))
	}
	return b.consume(ctx, topic, inv, false, opts...)
}

func (b *Broker) consume(
	ctx context.Context,
	topic string,
	fn spi.Invoker,
	auto bool,
	opts ...spi.SubscribeOption,
) error {
	o := spi.SubscribeOptions{Concurrency: 1, Prefetch: 16}
	if err := contract.ApplyOptions(&o, opts, "natsbroker: nil subscription option"); err != nil {
		return err
	}
	if o.ConsumerGroup == "" {
		// Stable, valid durable names, including for dotted and wildcard subjects.
		hash := sha256.Sum256([]byte(b.cfg.name + "\x00" + topic))
		o.ConsumerGroup = cmp.Or(b.cfg.group, fmt.Sprintf("ggo-%x", hash[:16]))
	}
	if o.Concurrency < 1 || o.Prefetch < 1 || !validJSName(o.ConsumerGroup) {
		return errors.New("natsbroker: invalid subscription configuration")
	}
	if _, err := b.ensureConn(ctx); err != nil {
		return err
	}
	if !b.begin() {
		return errors.New("natsbroker: broker closed")
	}
	defer b.wg.Done()
	c, err := b.js.CreateOrUpdateConsumer(ctx, b.cfg.stream.name, jetstream.ConsumerConfig{
		Durable: o.ConsumerGroup, FilterSubject: topic, AckPolicy: jetstream.AckExplicitPolicy,
		MaxDeliver: b.cfg.stream.maxDeliver, MaxAckPending: o.Prefetch,
	})
	if err != nil {
		return fmt.Errorf("natsbroker: create durable %s: %w", o.ConsumerGroup, err)
	}
	failed := make(chan error, 1)
	report := func(err error) {
		select {
		case failed <- err:
		default:
		}
	}
	handle := func(raw jetstream.Msg) {
		defer func() {
			if rec := recover(); rec != nil {
				b.cfg.logger.ErrorContext(ctx, "nats jetstream callback panic",
					"topic", raw.Subject(), "panic", rec, "stack", string(debug.Stack()))
				report(fmt.Errorf("natsbroker: delivery callback panic: %v", rec))
			}
		}()
		select {
		case <-ctx.Done():
			_ = raw.Nak()
			return
		case <-b.serveEnd:
			_ = raw.Nak()
			return
		default:
		}
		if err := b.dispatchJS(ctx, raw, fn, auto); err != nil && ctx.Err() == nil && !b.isDraining() {
			// Do not terminate consume() on transient delivery/DLQ errors; log and keep consuming.
			b.cfg.logger.ErrorContext(ctx, "nats jetstream delivery error", "topic", raw.Subject(), "error", err)
		}
	}
	var workers []jetstream.ConsumeContext
	defer func() {
		closed := make([]<-chan struct{}, len(workers))
		for i, w := range workers {
			closed[i] = w.Closed()
			w.Stop()
		}
		for _, done := range closed {
			<-done
		}
	}()
	count := min(o.Concurrency, o.Prefetch)
	for range count {
		worker, err := c.Consume(handle, jetstream.PullMaxMessages(o.Prefetch/count),
			jetstream.ConsumeErrHandler(func(_ jetstream.ConsumeContext, err error) { report(err) }))
		if err != nil {
			return fmt.Errorf("natsbroker: consume %s: %w", topic, err)
		}
		workers = append(workers, worker)
	}
	select {
	case <-ctx.Done():
		return nil
	case <-b.serveEnd:
		return nil
	case err := <-failed:
		return fmt.Errorf("natsbroker: delivery %s: %w", topic, err)
	}
}

func (b *Broker) dispatchJS(ctx context.Context, raw jetstream.Msg, fn spi.Invoker, auto bool) error {
	msg := fromNATSMsg(raw.Subject(), &nats.Msg{Header: raw.Headers(), Data: raw.Data()})
	d := &jsDelivery{b: b, raw: raw, msg: msg}
	var in any = d
	inbox := b.cfg.inbox
	if auto {
		in = msg
		if inbox != nil && msg.IdempotencyKey != "" {
			seen, err := inbox.MarkSeen(ctx, msg.IdempotencyKey)
			if err != nil {
				return errors.Join(err, d.Nack(ctx, true))
			}
			if seen {
				return d.Ack(ctx)
			}
		}
	}
	err := func() (err error) {
		defer func() {
			if rec := recover(); rec != nil {
				b.cfg.logger.ErrorContext(ctx, "nats jetstream handler panic",
					"topic", msg.Topic, "idempotency_key", msg.IdempotencyKey,
					"panic", rec, "stack", string(debug.Stack()))
				err = fmt.Errorf("natsbroker: handler panicked on topic %s", msg.Topic)
			}
		}()
		return b.invoke(ctx, msg, fn, in)
	}()
	if err == nil {
		if auto {
			ackCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			return d.Ack(ackCtx)
		}
		return nil
	}
	if ctx.Err() != nil || b.isDraining() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		var delErr error
		if auto && inbox != nil && msg.IdempotencyKey != "" {
			delErr = inbox.Delete(cleanupCtx, msg.IdempotencyKey)
		}
		// Never dead-letter or terminate on cancellation or drain; Nak for redelivery.
		settleErr := d.settle(cleanupCtx, nil, raw.Nak)
		if delErr != nil || settleErr != nil {
			b.cfg.logger.WarnContext(cleanupCtx, "nats jetstream cancel cleanup failed",
				"topic", msg.Topic, "error", errors.Join(delErr, settleErr))
		}
		return nil
	}
	meta, metaErr := raw.Metadata()
	if metaErr != nil {
		b.cfg.logger.WarnContext(ctx, "nats jetstream metadata lookup failed",
			"topic", msg.Topic, "error", metaErr)
	}
	exhausted := meta != nil && meta.NumDelivered >= uint64(b.cfg.stream.maxDeliver)
	if exhausted && b.cfg.onPoison != nil {
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					b.cfg.logger.ErrorContext(ctx, "nats jetstream onPoison callback panicked",
						"topic", msg.Topic, "panic", rec)
				}
			}()
			b.cfg.onPoison(ctx, msg, err)
		}()
	}
	var publishErr error
	settleErr := d.settle(ctx, nil, func() error {
		if exhausted && b.cfg.dlqTopic != "" && b.cfg.dlqTopic != msg.Topic {
			// Require the DLQ stream to confirm persistence before terminating the source.
			_, publishErr = b.js.PublishMsg(ctx, b.deadLetter(msg, err))
			if publishErr == nil {
				return raw.Term()
			}
			b.cfg.logger.ErrorContext(ctx, "nats jetstream maxDeliver reached and dlq publish failed; naking",
				"topic", msg.Topic, "dlq", b.cfg.dlqTopic,
				"num_delivered", meta.NumDelivered, "max_deliver", b.cfg.stream.maxDeliver, "error", publishErr)
		} else if exhausted {
			b.cfg.logger.ErrorContext(ctx, "nats jetstream maxDeliver reached without DLQ; message may be dropped",
				"topic", msg.Topic, "num_delivered", meta.NumDelivered,
				"max_deliver", b.cfg.stream.maxDeliver, "error", err)
		}
		var delErr error
		if auto && inbox != nil && msg.IdempotencyKey != "" {
			delErr = inbox.Delete(ctx, msg.IdempotencyKey)
		}
		return errors.Join(delErr, raw.Nak())
	})
	return errors.Join(publishErr, settleErr)
}
