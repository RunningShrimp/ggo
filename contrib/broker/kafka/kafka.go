// Package kafkabroker implements ordered, at-least-once Kafka consumption with
// franz-go. The broker owns its producer, including one supplied by the caller.
package kafkabroker

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/twmb/franz-go/pkg/kgo"
)

type Option func(*config) error
type config struct {
	name, group, dlq string
	brokers          []string
	opts             []kgo.Opt
	producer         *kgo.Client
	limit            int
	log              *slog.Logger
}

func option(ok bool, set func(*config)) Option {
	return func(c *config) error {
		if !ok {
			return errors.New("kafka: invalid option")
		}
		set(c)
		return nil
	}
}
func WithName(name string) Option {
	return option(strings.TrimSpace(name) != "", func(c *config) { c.name = name })
}
func WithBrokers(brokers ...string) Option {
	valid := len(brokers) > 0 && !slices.ContainsFunc(brokers, func(s string) bool { return strings.TrimSpace(s) == "" })
	return option(valid, func(c *config) { c.brokers = slices.Clone(brokers) })
}
func WithClientOptions(opts ...kgo.Opt) Option {
	return option(!slices.ContainsFunc(opts, func(o kgo.Opt) bool { return contract.IsNil(o) }), func(c *config) { c.opts = append(c.opts, opts...) })
}
func WithProducerClient(cl *kgo.Client) Option {
	return option(cl != nil, func(c *config) { c.producer = cl })
}
func WithConsumerGroup(group string) Option {
	return option(strings.TrimSpace(group) != "", func(c *config) { c.group = group })
}
func WithMaxInFlight(n int) Option { return option(n > 0, func(c *config) { c.limit = n }) }
func WithDLQTopic(topic string) Option {
	return option(strings.TrimSpace(topic) != "", func(c *config) { c.dlq = topic })
}
func WithLogger(l *slog.Logger) Option { return option(l != nil, func(c *config) { c.log = l }) }

type Broker struct {
	cfg      config
	pulls    context.Context
	stop     context.CancelFunc
	mu       sync.Mutex
	active   int
	idle     chan struct{}
	workers  chan struct{}
	once     sync.Once
	stopDone chan struct{}
	closeErr error
}

func New(opts ...Option) (*Broker, error) {
	c := config{name: "kafka", limit: 64, log: slog.Default()}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("kafka: nil option")
		}
		if err := opt(&c); err != nil {
			return nil, err
		}
	}
	if len(c.brokers) == 0 && c.producer == nil {
		return nil, errors.New("kafka: seed brokers or producer required")
	}
	if c.producer != nil {
		c.opts = slices.Concat(c.producer.Opts(), c.opts)
	}
	if len(c.brokers) > 0 {
		c.opts = append(c.opts, kgo.SeedBrokers(c.brokers...))
	}
	if c.producer == nil {
		cl, err := kgo.NewClient(c.opts...)
		if err != nil {
			return nil, fmt.Errorf("kafka: producer: %w", err)
		}
		c.producer = cl
	}
	b := &Broker{cfg: c, idle: make(chan struct{}), stopDone: make(chan struct{}), workers: make(chan struct{}, c.limit)}
	b.pulls, b.stop = context.WithCancel(context.Background())
	return b, nil
}

func (b *Broker) Client() *kgo.Client               { return b.cfg.producer }
func (b *Broker) AsWorkerTransport() host.Transport { return b }
func (b *Broker) Health(ctx context.Context) error  { return b.Client().Ping(ctx) }
func (b *Broker) Name() string                      { return b.cfg.name }
func (b *Broker) Role() host.TransportRole          { return host.RoleWorker }
func (b *Broker) Bind(ctx context.Context) (host.EndpointAddr, error) {
	return host.EndpointAddr{Protocol: "kafka", Addr: b.cfg.name}, b.Health(ctx)
}
func (b *Broker) Serve(ctx context.Context) error {
	select {
	case <-ctx.Done():
		b.signal()
	case <-b.pulls.Done():
	}
	return nil
}
func (b *Broker) signal() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pulls.Err() == nil {
		b.stop()
		if b.active == 0 {
			close(b.idle)
		}
	}
}
func (b *Broker) begin() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pulls.Err() != nil {
		return errors.New("kafka: broker draining")
	}
	b.active++
	return nil
}
func (b *Broker) end() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.active--
	if b.active == 0 && b.pulls.Err() != nil {
		close(b.idle)
	}
}

func (b *Broker) Drain(ctx context.Context) error { return b.OnStop(ctx) }
func (b *Broker) OnStop(ctx context.Context) error {
	b.once.Do(func() {
		b.signal()
		go func() {
			defer close(b.stopDone)
			defer func() {
				if rec := recover(); rec != nil {
					b.cfg.log.ErrorContext(context.WithoutCancel(ctx), "kafka: shutdown panic", "panic", rec)
				}
			}()
			<-b.idle
			flushCtx := ctx
			var cancel context.CancelFunc
			if _, ok := flushCtx.Deadline(); !ok || flushCtx.Err() != nil {
				flushCtx, cancel = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
			}
			b.closeErr = b.Client().Flush(flushCtx)
			b.Client().Close()
		}()
	})
	select {
	case <-b.stopDone:
		return b.closeErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *Broker) Publish(ctx context.Context, m spi.Message) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.begin(); err != nil {
		return err
	}
	defer b.end()
	return b.send(ctx, m)
}
func (b *Broker) send(ctx context.Context, m spi.Message) error {
	if m.Topic == "" {
		return errors.New("kafka: empty topic")
	}
	h := make(map[string]string, len(m.Headers)+8)
	maps.Copy(h, m.Headers)
	if m.ID == "" && h["ce-id"] == "" {
		m.ID = rand.Text()
	}
	if m.Time.IsZero() {
		m.Time = time.Now().UTC()
	}
	h["ce-specversion"] = "1.0"
	h["ce-type"] = cmp.Or(m.Type, h["ce-type"], m.Topic)
	h["ce-source"] = cmp.Or(m.Source, h["ce-source"], "/"+b.cfg.name)
	h["ce-time"] = m.Time.Format(time.RFC3339Nano)
	for k, v := range map[string]string{"ce-id": m.ID, "ce-subject": m.Subject, "content-type": m.ContentType, "ce-idempotencykey": m.IdempotencyKey, "traceparent": m.TraceParent} {
		if v != "" {
			h[k] = v
		}
	}
	r := &kgo.Record{Topic: m.Topic, Key: []byte(m.Key), Value: bytes.Clone(m.Payload), Timestamp: m.Time}
	for k, v := range h {
		r.Headers = append(r.Headers, kgo.RecordHeader{Key: k, Value: []byte(v)})
	}
	return b.Client().ProduceSync(ctx, r).FirstErr()
}

func decode(r *kgo.Record) spi.Message {
	h := make(map[string]string, len(r.Headers))
	for _, v := range r.Headers {
		h[v.Key] = string(v.Value)
	}
	when, err := time.Parse(time.RFC3339Nano, h["ce-time"])
	if err != nil {
		when = r.Timestamp
	}
	return spi.Message{Topic: r.Topic, Key: string(r.Key), Payload: bytes.Clone(r.Value), Headers: h,
		ID: h["ce-id"], Type: h["ce-type"], Source: h["ce-source"], Subject: h["ce-subject"], Time: when,
		ContentType: h["content-type"], TraceParent: h["traceparent"], IdempotencyKey: h["ce-idempotencykey"]}
}

type delivery struct {
	msg   spi.Message
	state atomic.Uint32
}

const (
	acked uint32 = iota + 1
	retry
	rejected
)

func (d *delivery) Message() spi.Message { return d.msg }
func (d *delivery) settle(ctx context.Context, state uint32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	d.state.CompareAndSwap(0, state)
	return nil
}

// Ack marks the offset as committable. The poll loop commits each partition's
// contiguous acknowledged prefix synchronously before permitting rebalances.
func (d *delivery) Ack(ctx context.Context) error { return d.settle(ctx, acked) }
func (d *delivery) Nack(ctx context.Context, requeue bool) error {
	if requeue {
		return d.settle(ctx, retry)
	}
	return d.settle(ctx, rejected)
}

func (b *Broker) Subscribe(ctx context.Context, topic string, fn func(context.Context, spi.Message) error) error {
	if fn == nil {
		return errors.New("kafka: nil handler")
	}
	return b.SubscribeDelivery(ctx, topic, func(ctx context.Context, d spi.Delivery) error {
		if err := fn(ctx, d.Message()); err != nil {
			return err
		}
		return d.Ack(context.WithoutCancel(ctx))
	})
}

func (b *Broker) SubscribeDelivery(ctx context.Context, topic string, fn func(context.Context, spi.Delivery) error, opts ...spi.SubscribeOption) error {
	if topic == "" || fn == nil {
		return errors.New("kafka: topic and handler required")
	}
	o := spi.SubscribeOptions{ConsumerGroup: cmp.Or(b.cfg.group, b.cfg.name), Concurrency: 1, Prefetch: 16}
	for _, opt := range opts {
		if opt == nil {
			return errors.New("kafka: nil subscription option")
		}
		if err := opt(&o); err != nil {
			return err
		}
	}
	if o.ConsumerGroup == "" || o.Concurrency < 1 || o.Prefetch < 1 {
		return errors.New("kafka: invalid subscription")
	}
	if err := b.begin(); err != nil {
		return err
	}
	defer b.end()
	pull, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(b.pulls, cancel)()
	clientOpts := append(slices.Clone(b.cfg.opts), kgo.ConsumerGroup(o.ConsumerGroup), kgo.ConsumeTopics(topic), kgo.DisableAutoCommit(), kgo.BlockRebalanceOnPoll())
	cl, err := kgo.NewClient(clientOpts...)
	if err != nil {
		return fmt.Errorf("kafka: consumer: %w", err)
	}
	defer cl.CloseAllowingRebalance()
	for pull.Err() == nil {
		fs := cl.PollRecords(pull, o.Prefetch)
		if pull.Err() != nil {
			return nil
		}
		if err = fs.Err(); err != nil {
			if fatalErr := b.checkFetchErrors(ctx, fs); fatalErr != nil {
				return fatalErr
			}
			if fs.NumRecords() == 0 {
				cl.AllowRebalance()
				select {
				case <-pull.Done():
					return nil
				case <-time.After(100 * time.Millisecond):
				}
				continue
			}
		}
		err = b.process(ctx, cl, fs, fn, min(b.cfg.limit, o.Concurrency, o.Prefetch))
		cl.AllowRebalance()
		if err != nil {
			return err
		}
	}
	return nil
}

func (b *Broker) checkFetchErrors(ctx context.Context, fs kgo.Fetches) error {
	for _, fe := range fs.Errors() {
		if errors.Is(fe.Err, kgo.ErrClientClosed) {
			return fmt.Errorf("kafka: fetch: %w", fe.Err)
		}
		b.cfg.log.WarnContext(ctx, "kafka: transient fetch error",
			"topic", fe.Topic, "partition", fe.Partition, "error", fe.Err)
	}
	return nil
}

// Serialize each partition independently. If a handler fails, keep the
// unacknowledged suffix uncommitted and surface the failure to the subscriber.
func (b *Broker) process(ctx context.Context, cl *kgo.Client, fs kgo.Fetches, fn func(context.Context, spi.Delivery) error, limit int) error {
	groups := make(map[int32][]*kgo.Record)
	fs.EachRecord(func(r *kgo.Record) { groups[r.Partition] = append(groups[r.Partition], r) })
	slots := make(chan struct{}, min(limit, len(groups)))
	var mu sync.Mutex
	var wg sync.WaitGroup
	var last []*kgo.Record
	var failures []error
	for _, batch := range groups {
		slots <- struct{}{}
		select {
		case b.workers <- struct{}{}:
		case <-ctx.Done():
			<-slots
			continue
		case <-b.pulls.Done():
			<-slots
			continue
		}
		wg.Go(func() {
			var err error
			var prefix *kgo.Record
			defer func() {
				if rec := recover(); rec != nil {
					err = fmt.Errorf("kafka: worker panic: %v", rec)
				}
				mu.Lock()
				if prefix != nil {
					last = append(last, prefix)
				}
				if err != nil {
					failures = append(failures, err)
				}
				mu.Unlock()
				<-b.workers
				<-slots
			}()
			for _, r := range batch {
				if ctx.Err() != nil || b.pulls.Err() != nil {
					return
				}
				if err = b.handle(ctx, r, fn); err != nil {
					return
				}
				prefix = r
			}
		})
	}
	wg.Wait()
	if len(last) > 0 {
		// A callback may cancel its own subscription immediately after Ack.
		// Finish just that acknowledged prefix with a bounded final commit.
		commit, stop := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer stop()
		if err := cl.CommitRecords(commit, last...); err != nil {
			failures = append(failures, fmt.Errorf("kafka: commit: %w", err))
		}
	}
	return errors.Join(failures...)
}

func (b *Broker) handle(ctx context.Context, r *kgo.Record, fn func(context.Context, spi.Delivery) error) error {
	for attempt := 0; ; attempt++ {
		d := &delivery{msg: decode(r)}
		err := func() (err error) {
			defer func() {
				if rec := recover(); rec != nil {
					b.cfg.log.ErrorContext(ctx, "Kafka handler panic", "topic", r.Topic, "stack", string(debug.Stack()))
					err = errors.New("kafka: handler panic")
				}
			}()
			return fn(ctx, d)
		}()
		state := d.state.Load()
		if err == nil && state == acked {
			return nil
		}
		if err == nil && state == rejected && b.cfg.dlq == "" {
			return nil
		}
		if ctx.Err() == nil && (state == retry || (err != nil && state == 0)) && attempt < 2 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-b.pulls.Done():
				return context.Canceled
			case <-time.After(time.Duration(attempt+1) * 10 * time.Millisecond):
				continue
			}
		}
		if b.cfg.dlq != "" && r.Topic != b.cfg.dlq && state != acked {
			dead := decode(r)
			dead.Topic = b.cfg.dlq
			dead.Headers["x-original-topic"] = r.Topic
			if sendErr := b.send(ctx, dead); sendErr != nil {
				return errors.Join(err, fmt.Errorf("kafka: DLQ: %w", sendErr))
			}
			return nil
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("kafka: unsettled %s[%d] offset %d", r.Topic, r.Partition, r.Offset)
	}
}
