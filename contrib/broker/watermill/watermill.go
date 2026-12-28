package watermillbroker

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/ThreeDotsLabs/watermill/message"
)

type config struct {
	name, source, deadTopic string
	timeout                 time.Duration
	pub, dead               message.Publisher
	sub                     message.Subscriber
	log                     *slog.Logger
}
type Option func(*config) error

func option(valid bool, set func(*config)) Option {
	return func(c *config) error {
		if !valid {
			return errors.New("watermill: invalid option")
		}
		set(c)
		return nil
	}
}
func WithName(name string) Option {
	return option(strings.TrimSpace(name) != "", func(c *config) { c.name = name })
}
func WithPublisher(pub message.Publisher) Option {
	return option(!contract.IsNil(pub), func(c *config) { c.pub = pub })
}
func WithSubscriber(sub message.Subscriber) Option {
	return option(!contract.IsNil(sub), func(c *config) { c.sub = sub })
}
func WithDefaultSource(src string) Option {
	return option(strings.TrimSpace(src) != "", func(c *config) { c.source = src })
}
func WithDrainTimeout(d time.Duration) Option {
	return option(d > 0, func(c *config) { c.timeout = d })
}
func WithDLQPublisher(pub message.Publisher, topic string) Option {
	return option(!contract.IsNil(pub) && strings.TrimSpace(topic) != "", func(c *config) { c.dead, c.deadTopic = pub, topic })
}
func WithLogger(l *slog.Logger) Option { return option(l != nil, func(c *config) { c.log = l }) }

type Broker struct {
	cfg    config
	worker host.Transport
	mu     sync.Mutex
	group  string
	pulls  context.Context
	stop   context.CancelFunc
	active int
	idle   chan struct{}
}

// Subscriptions can start independently of the host. Even a bind rollback
// (Drain before Serve) must stop their pulls and wait for their handlers.
type worker struct {
	*host.WorkerTransport
	b *Broker
}

func (w worker) Drain(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, w.b.cfg.timeout)
	defer cancel()
	w.b.stopPulls()
	if err := w.WorkerTransport.Drain(ctx); err != nil {
		return err
	}
	select {
	case <-w.b.idle:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func New(opts ...Option) (*Broker, error) {
	c := config{name: "watermill", source: "/ggo", timeout: 10 * time.Second, log: slog.Default()}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("watermill: nil option")
		}
		if err := opt(&c); err != nil {
			return nil, err
		}
	}
	if c.pub == nil && c.sub == nil {
		return nil, errors.New("watermill: publisher or subscriber required")
	}
	b := &Broker{cfg: c, idle: make(chan struct{})}
	w, err := host.NewWorkerTransport(host.WithWorkerName(c.name), host.WithDrainTimeout(c.timeout), host.WithWorkerRun(b.run))
	if err != nil {
		return nil, err
	}
	b.worker = worker{w, b}
	b.pulls, b.stop = context.WithCancel(context.Background())
	return b, nil
}

// AsWorkerTransport stops pulling before waiting for active handlers. The
// injected drivers remain caller-owned and may be closed after Drain.
func (b *Broker) AsWorkerTransport() host.Transport { return b.worker }
func (b *Broker) Publisher() message.Publisher      { return b.cfg.pub }
func (b *Broker) Subscriber() message.Subscriber    { return b.cfg.sub }

func (b *Broker) run(ctx context.Context, stop <-chan struct{}) error {
	select {
	case <-ctx.Done():
	case <-stop:
	}
	b.stopPulls()
	<-b.idle
	return nil
}

func (b *Broker) stopPulls() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pulls.Err() == nil {
		b.stop()
		if b.active == 0 {
			close(b.idle)
		}
	}
}

func (b *Broker) endSubscription() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.active--
	if b.active == 0 && b.pulls.Err() != nil {
		close(b.idle)
	}
}

func (b *Broker) Publish(ctx context.Context, msg spi.Message) error {
	if b.cfg.pub == nil || msg.Topic == "" {
		return errors.New("watermill: publisher and topic required")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if msg.ID == "" && msg.Headers[CEID] == "" {
		msg.ID = rand.Text()
	}
	if msg.Time.IsZero() && msg.Headers[CETime] == "" {
		msg.Time = time.Now().UTC()
	}
	wm, err := ToWatermillMessage(msg, b.cfg.source)
	if err != nil {
		return err
	}
	wm.SetContext(ctx)
	return b.cfg.pub.Publish(msg.Topic, wm)
}

type delivery struct {
	b       *Broker
	raw     *message.Message
	msg     spi.Message
	settled atomic.Bool
}

func (d *delivery) Message() spi.Message { return d.msg }
func (d *delivery) Ack(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if d.settled.CompareAndSwap(false, true) {
		d.raw.Ack()
	}
	return nil
}
func (d *delivery) Nack(ctx context.Context, requeue bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if requeue {
		if d.settled.CompareAndSwap(false, true) {
			d.raw.Nack()
		}
		return nil
	}
	return d.reject(ctx, true)
}

// A terminal rejection is acknowledged only after the configured DLQ succeeds.
// Watermill provides no native Term: explicit Nack(false) without a DLQ discards.
func (d *delivery) reject(ctx context.Context, terminal bool) (err error) {
	if !d.settled.CompareAndSwap(false, true) {
		return nil
	}
	if !terminal && ctx.Err() != nil {
		d.raw.Nack()
		return nil
	}
	defer func() {
		if rec := recover(); rec != nil {
			d.raw.Nack()
			err = errors.New("watermill: DLQ publisher panicked")
		}
	}()
	if p := d.b.cfg.dead; p != nil && d.msg.Topic != d.b.cfg.deadTopic {
		copy := d.raw.Copy()
		copy.SetContext(ctx)
		copy.Metadata.Set("x-original-topic", d.msg.Topic)
		if err = p.Publish(d.b.cfg.deadTopic, copy); err != nil {
			d.raw.Nack()
			return err
		}
		d.raw.Ack()
	} else if terminal {
		d.raw.Ack()
	} else {
		d.raw.Nack()
	}
	return nil
}

func (b *Broker) Subscribe(ctx context.Context, topic string, fn func(context.Context, spi.Message) error) error {
	if fn == nil {
		return errors.New("watermill: nil handler")
	}
	return b.SubscribeDelivery(ctx, topic, func(ctx context.Context, d spi.Delivery) error {
		if err := fn(ctx, d.Message()); err != nil {
			return err
		}
		return d.Ack(context.WithoutCancel(ctx))
	})
}

// SubscribeDelivery uses the group configured on the injected Watermill
// subscriber. A declared group binds this adapter to that logical group.
// Driver-level prefetch is configured natively; the local limit caps handlers.
func (b *Broker) SubscribeDelivery(ctx context.Context, topic string, fn func(context.Context, spi.Delivery) error, opts ...spi.SubscribeOption) error {
	if b.cfg.sub == nil || topic == "" || fn == nil {
		return errors.New("watermill: subscriber, topic and handler required")
	}
	o := spi.SubscribeOptions{Concurrency: 1, Prefetch: 16}
	for _, opt := range opts {
		if opt == nil {
			return errors.New("watermill: nil subscription option")
		}
		if err := opt(&o); err != nil {
			return err
		}
	}
	if o.Concurrency < 1 || o.Prefetch < 1 {
		return errors.New("watermill: invalid limits")
	}
	b.mu.Lock()
	if b.pulls.Err() != nil || (b.group != "" && o.ConsumerGroup != "" && o.ConsumerGroup != b.group) {
		b.mu.Unlock()
		return errors.New("watermill: draining or conflicting consumer group")
	}
	if o.ConsumerGroup != "" {
		b.group = o.ConsumerGroup
	}
	b.active++
	b.mu.Unlock()
	defer b.endSubscription()

	// The pull context is canceled on drain, while handler contexts remain live.
	pull, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(b.pulls, cancel)()
	in, err := b.cfg.sub.Subscribe(pull, topic)
	if err != nil {
		return err
	}
	if in == nil {
		return errors.New("watermill: nil subscription channel")
	}
	var wg sync.WaitGroup
	for range min(o.Concurrency, o.Prefetch) {
		wg.Go(func() {
			for {
				select {
				case <-pull.Done():
					return
				case wm, ok := <-in:
					if !ok {
						return
					}
					if wm == nil {
						continue
					}
					if pull.Err() != nil {
						wm.Nack()
						return
					}
					b.handle(ctx, topic, wm, fn)
				}
			}
		})
	}
	wg.Wait()
	return nil
}

func (b *Broker) handle(ctx context.Context, topic string, wm *message.Message, fn func(context.Context, spi.Delivery) error) {
	d := &delivery{b: b, raw: wm, msg: FromWatermillMessage(topic, wm)}
	defer func() {
		if rec := recover(); rec != nil {
			b.cfg.log.ErrorContext(ctx, "Watermill handler panic", "topic", topic, "stack", string(debug.Stack()))
		}
		if err := d.reject(ctx, false); err != nil {
			b.cfg.log.ErrorContext(ctx, "Watermill DLQ failed", "topic", topic, "error", err)
		}
	}()
	if err := fn(ctx, d); err != nil {
		b.cfg.log.ErrorContext(ctx, "Watermill handler failed", "topic", topic, "error", err)
	}
}
