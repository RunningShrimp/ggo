// Package kafkabroker implements ordered, at-least-once Kafka consumption with
// franz-go. The broker closes only producers it creates; borrowed producers
// remain owned by the caller.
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
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
)

// Option configures a Kafka Broker.
type Option func(*config) error
type config struct {
	name, group, dlq string
	brokers          []string
	producerOpts     []kgo.Opt
	opts             []kgo.Opt
	invokers         []spi.Middleware
	producer         *kgo.Client
	ownedProducer    bool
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

// WithName overrides the component and transport name.
func WithName(name string) Option {
	return option(strings.TrimSpace(name) != "", func(c *config) { c.name = name })
}

// WithBrokers sets the Kafka seed broker addresses.
func WithBrokers(brokers ...string) Option {
	valid := len(brokers) > 0 && !slices.ContainsFunc(brokers, func(s string) bool {
		return strings.TrimSpace(s) == ""
	})
	return option(valid, func(c *config) { c.brokers = slices.Clone(brokers) })
}

// WithClientOptions appends franz-go options applied to created clients.
func WithClientOptions(opts ...kgo.Opt) Option {
	valid := !slices.ContainsFunc(opts, func(o kgo.Opt) bool { return contract.IsNil(o) })
	return option(valid, func(c *config) { c.opts = append(c.opts, opts...) })
}

// WithProducerClient borrows a caller-managed producer client. OnStop flushes
// pending records but does not close a borrowed client.
func WithProducerClient(cl *kgo.Client) Option {
	return option(cl != nil, func(c *config) {
		c.producer = cl
		c.ownedProducer = false
	})
}

// WithConsumerGroup sets the default consumer group ID for subscriptions.
func WithConsumerGroup(group string) Option {
	return option(strings.TrimSpace(group) != "", func(c *config) { c.group = group })
}

// WithMaxInFlight limits concurrent partition workers across subscriptions.
func WithMaxInFlight(n int) Option { return option(n > 0, func(c *config) { c.limit = n }) }

// WithDLQTopic sets the dead-letter topic for rejected or exhausted messages.
func WithDLQTopic(topic string) Option {
	return option(strings.TrimSpace(topic) != "", func(c *config) { c.dlq = topic })
}

// WithLogger sets the structured logger used by the broker.
func WithLogger(l *slog.Logger) Option { return option(l != nil, func(c *config) { c.log = l }) }

// WithInvokerMiddleware installs SPI middleware invoked around Kafka message handlers.
func WithInvokerMiddleware(mws ...spi.Middleware) Option {
	return func(c *config) error {
		for _, mw := range mws {
			if mw == nil {
				return errors.New("kafka: nil invoker middleware")
			}
		}
		c.invokers = append(c.invokers, mws...)
		return nil
	}
}

func isSensitiveHeader(k string) bool {
	switch k {
	case "authorization", "cookie", "proxy-authorization", "x-api-key", "baggage":
		return true
	default:
		return false
	}
}

// Broker implements spi.Publisher, spi.Subscriber, spi.DeliverySubscriber,
// and host.Transport (RoleWorker) backed by Kafka.
type Broker struct {
	cfg      config
	pulls    context.Context
	stop     context.CancelFunc
	mu       sync.Mutex
	active   int
	idle     chan struct{}
	workers  chan struct{}
	once     sync.Once
	stopWG   sync.WaitGroup
	stopDone chan struct{}
	closeErr error
}

// New constructs a validated Kafka Broker.
func New(opts ...Option) (*Broker, error) {
	c := config{name: "kafka", limit: 64, log: slog.Default()}
	if err := contract.ApplyOptions(&c, opts, "kafka: nil option"); err != nil {
		return nil, err
	}
	if len(c.brokers) == 0 && c.producer == nil {
		return nil, errors.New("kafka: seed brokers or producer required")
	}
	if c.producer != nil {
		c.producerOpts = slices.Clone(c.producer.Opts())
		c.ownedProducer = false
	} else {
		c.ownedProducer = true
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
	b := &Broker{
		cfg:      c,
		idle:     make(chan struct{}),
		stopDone: make(chan struct{}),
		workers:  make(chan struct{}, c.limit),
	}
	b.pulls, b.stop = context.WithCancel(context.Background())
	return b, nil
}

// Client returns the broker's underlying franz-go producer client.
func (b *Broker) Client() *kgo.Client { return b.cfg.producer }

// AsWorkerTransport returns the broker as a host.Transport with RoleWorker.
func (b *Broker) AsWorkerTransport() host.Transport { return b }

// Health pings the Kafka cluster using the producer client.
func (b *Broker) Health(ctx context.Context) error { return b.Client().Ping(ctx) }

// Name returns the configured broker component name.
func (b *Broker) Name() string { return b.cfg.name }

// Role returns host.RoleWorker.
func (b *Broker) Role() host.TransportRole { return host.RoleWorker }

// Bind verifies connectivity and returns the Kafka endpoint descriptor.
func (b *Broker) Bind(ctx context.Context) (host.EndpointAddr, error) {
	return host.EndpointAddr{Protocol: "kafka", Addr: b.cfg.name}, b.Health(ctx)
}

// Serve blocks until ctx is canceled or the broker begins draining.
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

// Drain stops accepting new work and flushes pending messages, delegating to OnStop.
func (b *Broker) Drain(ctx context.Context) error { return b.OnStop(ctx) }

// OnStop waits for active operations to drain, flushes pending records, and
// closes the producer client only when this broker created it.
func (b *Broker) OnStop(ctx context.Context) error {
	b.once.Do(func() {
		b.signal()
		b.stopWG.Go(func() {
			defer close(b.stopDone)
			defer func() {
				if rec := recover(); rec != nil {
					b.cfg.log.ErrorContext(context.WithoutCancel(ctx), "kafka: shutdown panic",
						"panic", rec, "stack", string(debug.Stack()))
				}
			}()
			<-b.idle
			flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			b.closeErr = b.Client().Flush(flushCtx)
			if b.cfg.ownedProducer {
				b.Client().Close()
			}
		})
	})
	select {
	case <-b.stopDone:
		return b.closeErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Publish synchronously produces m to Kafka with CloudEvents headers.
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
	headers := map[string]string{
		"ce-id":             m.ID,
		"ce-subject":        m.Subject,
		"content-type":      m.ContentType,
		"ce-idempotencykey": m.IdempotencyKey,
		"traceparent":       m.TraceParent,
	}
	for k, v := range headers {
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

// Message returns the decoded Kafka message.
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

// Nack schedules retry when requeue is true, or rejects to the DLQ otherwise.
func (d *delivery) Nack(ctx context.Context, requeue bool) error {
	if requeue {
		return d.settle(ctx, retry)
	}
	return d.settle(ctx, rejected)
}

// Subscribe consumes messages from topic with automatic Ack on nil error.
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

type topicPartition struct {
	topic     string
	partition int32
}

type partitionBackoff struct {
	delay    time.Duration
	resumeAt time.Time
}

const (
	minPartitionBackoff = 50 * time.Millisecond
	maxPartitionBackoff = time.Second
)

func consumerClientOpts(producerOpts, extraOpts []kgo.Opt, group, topic string) []kgo.Opt {
	out := make([]kgo.Opt, 0, len(producerOpts)+len(extraOpts)+4)
	for _, opt := range producerOpts {
		switch opt.(type) {
		case kgo.ProducerOpt, kgo.ConsumerOpt, kgo.GroupOpt:
			continue
		}
		out = append(out, opt)
	}
	for _, opt := range extraOpts {
		if _, isProducerOnly := opt.(kgo.ProducerOpt); isProducerOnly {
			continue
		}
		out = append(out, opt)
	}
	return append(out,
		kgo.ConsumerGroup(group),
		kgo.ConsumeTopics(topic),
		kgo.DisableAutoCommit(),
		kgo.BlockRebalanceOnPoll(),
	)
}

func (b *Broker) invoke(ctx context.Context, msg spi.Message, fn spi.Invoker, req any) error {
	ctx = contract.ClearPrincipal(ctx)
	fields := make(map[string]string, len(msg.Headers))
	for k, v := range msg.Headers {
		lk := strings.ToLower(k)
		if strings.HasPrefix(lk, ":") || isSensitiveHeader(lk) {
			continue
		}
		fields[lk] = v
	}
	m := &spi.CallMeta{
		Transport:      "mq",
		Operation:      msg.Topic,
		Metadata:       fields,
		IdempotencyKey: msg.IdempotencyKey,
		TraceParent:    cmp.Or(msg.TraceParent, fields["traceparent"]),
	}
	m.Principal, m.HasPrincipal = contract.PrincipalFromContext(ctx)
	_, err := spi.Chain(fn, b.cfg.invokers...)(ctx, m, req)
	return err
}

// SubscribeDelivery consumes messages from topic with explicit Ack/Nack settlement.
func (b *Broker) SubscribeDelivery(
	ctx context.Context,
	topic string,
	fn func(context.Context, spi.Delivery) error,
	opts ...spi.SubscribeOption,
) error {
	if topic == "" || fn == nil {
		return errors.New("kafka: topic and handler required")
	}
	ctx = contract.ClearPrincipal(ctx)
	o := spi.SubscribeOptions{ConsumerGroup: cmp.Or(b.cfg.group, b.cfg.name), Concurrency: 1, Prefetch: 16}
	if err := contract.ApplyOptions(&o, opts, "kafka: nil subscription option"); err != nil {
		return err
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
	clientOpts := consumerClientOpts(b.cfg.producerOpts, b.cfg.opts, o.ConsumerGroup, topic)
	var assignMu sync.Mutex
	assigned := make(map[topicPartition]struct{})
	paused := make(map[topicPartition]time.Time)
	backoffs := make(map[topicPartition]partitionBackoff)
	removePartitions := func(parts map[string][]int32) {
		assignMu.Lock()
		for t, ps := range parts {
			for _, p := range ps {
				tp := topicPartition{topic: t, partition: p}
				delete(assigned, tp)
				delete(paused, tp)
				delete(backoffs, tp)
			}
		}
		assignMu.Unlock()
	}
	clientOpts = append(clientOpts,
		kgo.OnPartitionsAssigned(func(_ context.Context, _ *kgo.Client, parts map[string][]int32) {
			assignMu.Lock()
			for t, ps := range parts {
				for _, p := range ps {
					assigned[topicPartition{topic: t, partition: p}] = struct{}{}
				}
			}
			assignMu.Unlock()
		}),
		kgo.OnPartitionsRevoked(func(_ context.Context, _ *kgo.Client, parts map[string][]int32) {
			removePartitions(parts)
		}),
		kgo.OnPartitionsLost(func(_ context.Context, _ *kgo.Client, parts map[string][]int32) {
			removePartitions(parts)
		}),
	)
	cl, err := kgo.NewClient(clientOpts...)
	if err != nil {
		return fmt.Errorf("kafka: consumer: %w", err)
	}
	defer cl.CloseAllowingRebalance()
	for pull.Err() == nil {
		earliest, allPaused := resumeDuePartitions(cl, &assignMu, assigned, paused)
		if allPaused {
			timer := time.NewTimer(max(time.Until(earliest), 0))
			select {
			case <-pull.Done():
				timer.Stop()
				return nil
			case <-timer.C:
			}
			continue
		}
		pollCtx := pull
		var stopPoll context.CancelFunc
		if !earliest.IsZero() {
			pollCtx, stopPoll = context.WithDeadline(pull, earliest)
		}
		fs := cl.PollRecords(pollCtx, o.Prefetch)
		pollTimedOut := stopPoll != nil && errors.Is(pollCtx.Err(), context.DeadlineExceeded)
		if stopPoll != nil {
			stopPoll()
		}
		if pull.Err() != nil {
			return nil
		}
		if pollTimedOut && fs.NumRecords() == 0 {
			cl.AllowRebalance()
			continue
		}
		if err = fs.Err(); err != nil && !pollTimedOut {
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
		rewind, progressed, procErr := b.process(ctx, cl, fs, fn, min(b.cfg.limit, o.Concurrency, o.Prefetch))
		assignMu.Lock()
		for _, tp := range progressed {
			delete(backoffs, tp)
		}
		if len(rewind) > 0 && pull.Err() == nil {
			cl.SetOffsets(rewind)
			toPause := make(map[string][]int32, len(rewind))
			now := time.Now()
			for t, parts := range rewind {
				for p := range parts {
					tp := topicPartition{topic: t, partition: p}
					delay := minPartitionBackoff
					if prev, ok := backoffs[tp]; ok {
						delay = min(prev.delay*2, maxPartitionBackoff)
					}
					until := now.Add(delay)
					backoffs[tp] = partitionBackoff{delay: delay, resumeAt: until}
					paused[tp] = until
					toPause[t] = append(toPause[t], p)
				}
			}
			cl.PauseFetchPartitions(toPause)
		}
		assignMu.Unlock()
		cl.AllowRebalance()
		if procErr != nil {
			return procErr
		}
	}
	return nil
}

func resumeDuePartitions(
	cl *kgo.Client,
	mu *sync.Mutex,
	assigned map[topicPartition]struct{},
	paused map[topicPartition]time.Time,
) (earliest time.Time, allPaused bool) {
	mu.Lock()
	if len(paused) == 0 {
		mu.Unlock()
		return time.Time{}, false
	}
	now := time.Now()
	toResume := make(map[string][]int32)
	for tp, until := range paused {
		if !now.Before(until) {
			toResume[tp.topic] = append(toResume[tp.topic], tp.partition)
			delete(paused, tp)
		} else if earliest.IsZero() || until.Before(earliest) {
			earliest = until
		}
	}
	allPaused = len(assigned) > 0 && len(paused) >= len(assigned) && !earliest.IsZero()
	mu.Unlock()
	if len(toResume) > 0 {
		cl.ResumeFetchPartitions(toResume)
	}
	return earliest, allPaused
}

func isFatalFetchError(err error) bool {
	if errors.Is(err, kgo.ErrClientClosed) {
		return true
	}
	for _, sentinel := range []*kerr.Error{
		kerr.TopicAuthorizationFailed,
		kerr.GroupAuthorizationFailed,
		kerr.ClusterAuthorizationFailed,
		kerr.TransactionalIDAuthorizationFailed,
		kerr.DelegationTokenAuthorizationFailed,
		kerr.SaslAuthenticationFailed,
		kerr.UnsupportedSaslMechanism,
		kerr.IllegalSaslState,
		kerr.InvalidTopicException,
		kerr.SecurityDisabled,
	} {
		if errors.Is(err, sentinel) {
			return true
		}
	}
	return false
}

func (b *Broker) checkFetchErrors(ctx context.Context, fs kgo.Fetches) error {
	for _, fe := range fs.Errors() {
		if isFatalFetchError(fe.Err) {
			return fmt.Errorf("kafka: fatal fetch error %s[%d]: %w", fe.Topic, fe.Partition, fe.Err)
		}
		b.cfg.log.WarnContext(ctx, "kafka: transient fetch error",
			"topic", fe.Topic, "partition", fe.Partition, "error", fe.Err)
	}
	return nil
}

// Serialize each partition independently. If a handler fails without a DLQ,
// commit only the contiguous acknowledged prefix and rewind that partition.
func (b *Broker) process(
	ctx context.Context,
	cl *kgo.Client,
	fs kgo.Fetches,
	fn func(context.Context, spi.Delivery) error,
	limit int,
) (map[string]map[int32]kgo.EpochOffset, []topicPartition, error) {
	groups := make(map[topicPartition][]*kgo.Record)
	fs.EachRecord(func(r *kgo.Record) {
		tp := topicPartition{topic: r.Topic, partition: r.Partition}
		groups[tp] = append(groups[tp], r)
	})
	slots := make(chan struct{}, min(limit, len(groups)))
	var mu sync.Mutex
	var wg sync.WaitGroup
	var last []*kgo.Record
	var progressed []topicPartition
	var failures []error
	var rewind map[string]map[int32]kgo.EpochOffset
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
		var err error
		var prefix *kgo.Record
		var retryRec *kgo.Record
		wg.Go(func() {
			defer func() {
				if rec := recover(); rec != nil {
					b.cfg.log.ErrorContext(ctx, "kafka: worker panic", "panic", rec, "stack", string(debug.Stack()))
					err = fmt.Errorf("kafka: worker panic: %v", rec)
				}
				mu.Lock()
				if prefix != nil {
					last = append(last, prefix)
					if retryRec == nil {
						progressed = append(progressed, topicPartition{topic: prefix.Topic, partition: prefix.Partition})
					}
				}
				if retryRec != nil {
					if rewind == nil {
						rewind = make(map[string]map[int32]kgo.EpochOffset)
					}
					if rewind[retryRec.Topic] == nil {
						rewind[retryRec.Topic] = make(map[int32]kgo.EpochOffset)
					}
					rewind[retryRec.Topic][retryRec.Partition] = kgo.EpochOffset{
						Offset: retryRec.Offset,
						Epoch:  retryRec.LeaderEpoch,
					}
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
				advance, retryLater, hErr := b.handle(ctx, r, fn)
				if advance {
					prefix = r
					continue
				}
				if retryLater {
					retryRec = r
					return
				}
				err = hErr
				return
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
	return rewind, progressed, errors.Join(failures...)
}

func (b *Broker) isStopping(ctx context.Context) bool {
	return ctx.Err() != nil || b.pulls.Err() != nil
}

func (b *Broker) handle(
	ctx context.Context,
	r *kgo.Record,
	fn func(context.Context, spi.Delivery) error,
) (advance, retryLater bool, err error) {
	for attempt := 0; ; attempt++ {
		d := &delivery{msg: decode(r)}
		callErr := func() (err error) {
			defer func() {
				if rec := recover(); rec != nil {
					b.cfg.log.ErrorContext(ctx, "kafka: handler panic",
						"topic", r.Topic, "partition", r.Partition, "offset", r.Offset,
						"panic", rec, "stack", string(debug.Stack()))
					err = errors.New("kafka: handler panic")
				}
			}()
			return b.invoke(ctx, d.msg, func(ctx context.Context, _ *spi.CallMeta, v any) (any, error) {
				return nil, fn(ctx, v.(spi.Delivery))
			}, d)
		}()
		state := d.state.Load()
		if state == acked {
			if callErr != nil {
				b.cfg.log.WarnContext(ctx, "kafka: handler returned error after ack",
					"topic", r.Topic, "partition", r.Partition, "offset", r.Offset, "error", callErr)
			}
			return true, false, nil
		}
		// Never dead-letter or commit offsets when shutting down or canceled.
		if b.isStopping(ctx) {
			return false, false, nil
		}
		if state == rejected {
			return b.deadLetterOrSkip(ctx, r, callErr)
		}
		if state == 0 && callErr == nil {
			b.cfg.log.ErrorContext(ctx, "kafka: unsettled delivery returned nil error, rewinding partition",
				"topic", r.Topic, "partition", r.Partition, "offset", r.Offset)
			return false, true, nil
		}
		if attempt < 2 {
			select {
			case <-ctx.Done():
				return false, false, nil
			case <-b.pulls.Done():
				return false, false, nil
			case <-time.After(time.Duration(attempt+1) * 10 * time.Millisecond):
				continue
			}
		}
		if b.isStopping(ctx) {
			return false, false, nil
		}
		if b.cfg.dlq != "" && r.Topic != b.cfg.dlq {
			return b.deadLetterOrSkip(ctx, r, callErr)
		}
		b.cfg.log.WarnContext(ctx, "kafka: handler failed without DLQ, rewinding partition",
			"topic", r.Topic, "partition", r.Partition, "offset", r.Offset, "error", callErr)
		return false, true, nil
	}
}

func (b *Broker) deadLetterOrSkip(
	ctx context.Context,
	r *kgo.Record,
	cause error,
) (advance, retryLater bool, err error) {
	if b.isStopping(ctx) {
		return false, false, nil
	}
	if b.cfg.dlq == "" || r.Topic == b.cfg.dlq {
		b.cfg.log.WarnContext(ctx, "kafka: rejected message skipped without DLQ",
			"topic", r.Topic, "partition", r.Partition, "offset", r.Offset, "error", cause)
		return true, false, nil
	}
	dead := decode(r)
	dead.Topic = b.cfg.dlq
	dead.Headers["x-original-topic"] = r.Topic
	dead.Type = cmp.Or(dead.Type, dead.Headers["ce-type"], r.Topic)
	if sendErr := b.send(ctx, dead); sendErr != nil {
		if b.isStopping(ctx) {
			return false, false, nil
		}
		b.cfg.log.ErrorContext(ctx, "kafka: DLQ publish failed, rewinding partition",
			"topic", r.Topic, "dlq", b.cfg.dlq, "partition", r.Partition, "offset", r.Offset, "error", sendErr)
		return false, true, nil
	}
	return true, false, nil
}
