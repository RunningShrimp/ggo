// Package natsbroker adapts github.com/nats-io/nats.go to core/spi.Publisher,
// core/spi.Subscriber, and core/host.Transport (RoleWorker) with W3C header
// propagation, Inbox idempotent deduplication, DLQ, and panic recovery.
package natsbroker

import (
	"cmp"
	"container/list"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	defaultName = "nats"
	// HeaderIdempotencyKey is the legacy header read as a fallback for ce-idempotencykey.
	HeaderIdempotencyKey = "X-Idempotency-Key"
	// HeaderMessageKey carries spi.Message.Key in NATS message headers.
	HeaderMessageKey = "X-Message-Key"
)

var (
	_ spi.Publisher  = (*Broker)(nil)
	_ spi.Subscriber = (*Broker)(nil)
	_ host.Transport = (*Broker)(nil)
)

type subscription interface {
	Drain() error
	Unsubscribe() error
}

type connIface interface {
	PublishMsg(m *nats.Msg) error
	Subscribe(subj string, cb nats.MsgHandler) (subscription, error)
	QueueSubscribe(subj, queue string, cb nats.MsgHandler) (subscription, error)
	Flush() error
	Drain() error
	Close()
}

type natsConnAdapter struct {
	nc *nats.Conn
}

// PublishMsg publishes a raw NATS message on the underlying connection.
func (a natsConnAdapter) PublishMsg(m *nats.Msg) error { return a.nc.PublishMsg(m) }

// Subscribe registers an asynchronous subscription for subj.
func (a natsConnAdapter) Subscribe(subj string, cb nats.MsgHandler) (subscription, error) {
	return a.nc.Subscribe(subj, cb)
}

// QueueSubscribe registers a queue-group subscription for subj.
func (a natsConnAdapter) QueueSubscribe(subj, queue string, cb nats.MsgHandler) (subscription, error) {
	return a.nc.QueueSubscribe(subj, queue, cb)
}

// Flush flushes outbound buffered messages to the NATS server.
func (a natsConnAdapter) Flush() error { return a.nc.Flush() }

// Drain drains active subscriptions and closes the connection.
func (a natsConnAdapter) Drain() error { return a.nc.Drain() }

// Close immediately closes the underlying NATS connection.
func (a natsConnAdapter) Close() { a.nc.Close() }

// Inbox provides idempotent consumer deduplication backed by memory, SQL, or Redis.
//
// Deprecated: use github.com/RunningShrimp/ggo/kit/outbox.
type Inbox interface {
	MarkSeen(ctx context.Context, key string) (duplicate bool, err error)
	Delete(ctx context.Context, key string) error
}

// InboxOption configures MemoryInbox.
type InboxOption func(*inboxConfig) error

type inboxConfig struct {
	maxEntries int
	ttl        time.Duration
}

// WithMaxEntries bounds the maximum number of keys retained in MemoryInbox.
func WithMaxEntries(n int) InboxOption {
	return contract.CheckedOption(n > 0, "natsbroker: maxEntries must be positive", func(c *inboxConfig) {
		c.maxEntries = n
	})
}

// WithInboxTTL configures how long deduplication keys remain active.
func WithInboxTTL(d time.Duration) InboxOption {
	return contract.CheckedOption(d > 0, "natsbroker: inbox TTL must be positive", func(c *inboxConfig) {
		c.ttl = d
	})
}

type inboxEntry struct {
	key       string
	expiresAt time.Time
}

// MemoryInbox is a bounded, thread-safe in-memory Inbox for tests and single-process use.
// Multi-instance production deployments should provide a SQL/Redis Inbox implementation.
//
// Deprecated: use github.com/RunningShrimp/ggo/kit/outbox.
type MemoryInbox struct {
	maxEntries int
	ttl        time.Duration
	mu         sync.Mutex
	entries    map[string]*list.Element
	order      *list.List
}

// NewMemoryInbox creates a bounded in-memory Inbox deduplicator.
func NewMemoryInbox(opts ...InboxOption) (*MemoryInbox, error) {
	cfg := inboxConfig{maxEntries: 10000, ttl: 24 * time.Hour}
	if err := contract.ApplyOptions(&cfg, opts, "natsbroker: nil inbox option"); err != nil {
		return nil, err
	}
	return &MemoryInbox{
		maxEntries: cfg.maxEntries,
		ttl:        cfg.ttl,
		entries:    make(map[string]*list.Element),
		order:      list.New(),
	}, nil
}

// MarkSeen records key if unseen and reports whether it was already present.
func (m *MemoryInbox) MarkSeen(_ context.Context, key string) (bool, error) {
	if key == "" {
		return false, nil
	}
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()
	if elem, ok := m.entries[key]; ok {
		ent := elem.Value.(inboxEntry)
		if now.Before(ent.expiresAt) {
			return true, nil
		}
		m.order.Remove(elem)
		delete(m.entries, key)
	}
	for m.order.Len() >= m.maxEntries {
		front := m.order.Front()
		if front == nil {
			break
		}
		ent := front.Value.(inboxEntry)
		m.order.Remove(front)
		delete(m.entries, ent.key)
	}
	elem := m.order.PushBack(inboxEntry{key: key, expiresAt: now.Add(m.ttl)})
	m.entries[key] = elem
	return false, nil
}

// Delete removes key from the inbox so a subsequent redelivery is processed.
func (m *MemoryInbox) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	if elem, ok := m.entries[key]; ok {
		m.order.Remove(elem)
		delete(m.entries, key)
	}
	m.mu.Unlock()
	return nil
}

// Option configures a NATS Broker.
type Option func(*config) error

// WithInvokerMiddleware installs SPI middleware invoked around message handlers.
func WithInvokerMiddleware(mws ...spi.Middleware) Option {
	return func(c *config) error {
		for _, mw := range mws {
			if mw == nil {
				return errors.New("nil invoker middleware")
			}
		}
		c.invokers = append(c.invokers, mws...)
		return nil
	}
}

type config struct {
	stream   *jetStreamConfig
	invokers []spi.Middleware
	name     string
	group    string
	url      string
	logger   *slog.Logger
	inbox    Inbox
	dlqTopic string
	onPoison func(ctx context.Context, msg spi.Message, err error)
	conn     connIface
	natsOpts []nats.Option
}

// WithName overrides the broker component name.
func WithName(name string) Option {
	return contract.CheckedOption(name != "", "natsbroker: name must be non-empty", func(c *config) { c.name = name })
}

// WithConsumerGroup sets the Core NATS queue group (and default JetStream durable name).
func WithConsumerGroup(group string) Option {
	ok := strings.TrimSpace(group) != ""
	return contract.CheckedOption(ok, "natsbroker: consumer group must be non-empty", func(c *config) {
		c.group = group
	})
}

// WithURL sets the NATS server URL.
func WithURL(url string) Option {
	return contract.CheckedOption(url != "", "natsbroker: url must be non-empty", func(c *config) { c.url = url })
}

// WithLogger sets the structured logger used by the broker.
func WithLogger(l *slog.Logger) Option {
	return contract.CheckedOption(l != nil, "natsbroker: logger must not be nil", func(c *config) { c.logger = l })
}

// WithInbox configures an idempotent consumer Inbox deduplicator.
func WithInbox(in Inbox) Option {
	return contract.CheckedOption(!contract.IsNil(in), "natsbroker: inbox must not be nil", func(c *config) {
		c.inbox = in
	})
}

// WithDLQTopic sets the dead-letter subject for poisoned or rejected messages.
func WithDLQTopic(topic string) Option {
	return contract.CheckedOption(topic != "", "natsbroker: DLQ topic must be non-empty", func(c *config) {
		c.dlqTopic = topic
	})
}

// WithOnPoison registers a callback invoked for poisoned messages.
func WithOnPoison(fn func(ctx context.Context, msg spi.Message, err error)) Option {
	return contract.CheckedOption(fn != nil, "natsbroker: onPoison callback must not be nil", func(c *config) {
		c.onPoison = fn
	})
}

// WithNATSOptions appends native nats.Option values used when connecting.
func WithNATSOptions(opts ...nats.Option) Option {
	return contract.CheckedOption(true, "", func(c *config) { c.natsOpts = append(c.natsOpts, opts...) })
}

// WithConn supplies an existing native *nats.Conn to the broker.
func WithConn(nc *nats.Conn) Option {
	return contract.CheckedOption(nc != nil, "natsbroker: conn must not be nil", func(c *config) {
		c.conn = natsConnAdapter{nc: nc}
	})
}

func withConn(c connIface) Option {
	return func(cfg *config) error {
		if c == nil {
			return errors.New("natsbroker: conn must not be nil")
		}
		cfg.conn = c
		return nil
	}
}

// Broker implements spi.Publisher, spi.Subscriber, and host.Transport (RoleWorker).
type Broker struct {
	js       jetstream.JetStream
	cfg      config
	mu       sync.Mutex
	conn     connIface
	subs     []subscription
	draining bool
	closed   bool
	serveEnd chan struct{}
	wg       sync.WaitGroup
}

// New constructs a validated NATS Broker.
func New(opts ...Option) (*Broker, error) {
	cfg := config{
		name:   defaultName,
		url:    nats.DefaultURL,
		logger: slog.Default(),
	}
	if err := contract.ApplyOptions(&cfg, opts, "natsbroker: nil option"); err != nil {
		return nil, err
	}
	return &Broker{cfg: cfg, conn: cfg.conn, serveEnd: make(chan struct{})}, nil
}

// Name returns the configured broker name.
func (b *Broker) Name() string { return b.cfg.name }

// Role returns host.RoleWorker.
func (b *Broker) Role() host.TransportRole { return host.RoleWorker }

// Bind connects to NATS and returns the transport endpoint descriptor.
func (b *Broker) Bind(ctx context.Context) (host.EndpointAddr, error) {
	if _, err := b.ensureConn(ctx); err != nil {
		return host.EndpointAddr{}, err
	}
	return host.EndpointAddr{Protocol: "nats", Addr: b.cfg.url}, nil
}

// Serve blocks until ctx is canceled or Drain closes the broker.
func (b *Broker) Serve(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return nil
	case <-b.serveEnd:
		return nil
	}
}

// Drain drains subscriptions, waits for active callbacks, and drains the connection.
func (b *Broker) Drain(ctx context.Context) error {
	b.mu.Lock()
	if b.draining || b.closed {
		b.mu.Unlock()
		return nil
	}
	b.draining = true
	close(b.serveEnd)
	subs := append([]subscription(nil), b.subs...)
	b.subs = nil
	conn := b.conn
	b.mu.Unlock()

	// Drain subscriptions before setting b.closed so callbacks already queued
	// for those subscriptions are still admitted and tracked by b.wg.
	var errs []error
	for _, s := range subs {
		if err := s.Drain(); err != nil {
			errs = append(errs, fmt.Errorf("natsbroker: drain sub: %w", err))
		}
	}

	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()

	done := make(chan struct{})
	var waitWG sync.WaitGroup
	waitWG.Go(func() {
		defer close(done)
		defer func() {
			if rec := recover(); rec != nil {
				b.cfg.logger.ErrorContext(context.WithoutCancel(ctx), "natsbroker: drain wait panic", "panic", rec)
			}
		}()
		b.wg.Wait()
	})
	select {
	case <-done:
	case <-ctx.Done():
		errs = append(errs, fmt.Errorf("natsbroker: drain wait handlers: %w", ctx.Err()))
	}

	if conn != nil {
		flush := conn.Flush
		if native, ok := conn.(natsConnAdapter); ok {
			flushCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			defer cancel()
			flush = func() error { return native.nc.FlushWithContext(flushCtx) }
		}
		if err := flush(); err != nil {
			errs = append(errs, fmt.Errorf("natsbroker: flush: %w", err))
		}
		if err := conn.Drain(); err != nil {
			conn.Close()
			errs = append(errs, fmt.Errorf("natsbroker: drain conn: %w", err))
		}
	}
	return errors.Join(errs...)
}

// Publish sends msg to NATS or JetStream with CloudEvents headers.
func (b *Broker) Publish(ctx context.Context, msg spi.Message) error {
	if msg.Topic == "" {
		return errors.New("natsbroker: message topic is required")
	}
	conn, err := b.ensureConn(ctx)
	if err != nil {
		return err
	}
	nm := &nats.Msg{
		Subject: msg.Topic,
		Data:    msg.Payload,
		Header:  make(nats.Header, len(msg.Headers)+8),
	}
	for k, v := range msg.Headers {
		nm.Header.Set(k, v)
	}
	if msg.IdempotencyKey != "" {
		nm.Header.Set("ce-idempotencykey", msg.IdempotencyKey)
	}
	if msg.Key != "" {
		nm.Header.Set(HeaderMessageKey, msg.Key)
	}
	if headerGet(nm.Header, "ce-id") == "" && msg.ID == "" {
		msg.ID = rand.Text()
	}
	if msg.Time.IsZero() && headerGet(nm.Header, "ce-time") == "" {
		msg.Time = time.Now().UTC()
	}
	if !msg.Time.IsZero() {
		nm.Header.Set("ce-time", msg.Time.Format(time.RFC3339Nano))
	}
	nm.Header.Set("ce-specversion", "1.0")
	nm.Header.Set("ce-source", cmp.Or(msg.Source, headerGet(nm.Header, "ce-source"), "/"+b.cfg.name))
	nm.Header.Set("ce-type", cmp.Or(msg.Type, headerGet(nm.Header, "ce-type"), msg.Topic))
	for k, v := range map[string]string{
		"ce-id":        msg.ID,
		"ce-subject":   msg.Subject,
		"content-type": msg.ContentType,
		"traceparent":  msg.TraceParent,
	} {
		if v != "" {
			nm.Header.Set(k, v)
		}
	}
	if b.cfg.stream != nil {
		_, err = b.js.PublishMsg(ctx, nm, jetstream.WithExpectStream(b.cfg.stream.name))
	} else {
		err = conn.PublishMsg(nm)
	}
	if err != nil {
		return fmt.Errorf("natsbroker: publish %s: %w", msg.Topic, err)
	}
	return nil
}

// Subscribe registers a Core NATS (or queue-group) or JetStream subscription on topic.
func (b *Broker) Subscribe(
	ctx context.Context,
	topic string,
	fn func(ctx context.Context, msg spi.Message) error,
) error {
	if topic == "" || fn == nil {
		return errors.New("natsbroker: topic and handler are required")
	}
	if b.cfg.stream != nil {
		inv := func(ctx context.Context, _ *spi.CallMeta, v any) (any, error) {
			return nil, fn(ctx, v.(spi.Message))
		}
		return b.consume(ctx, topic, inv, true)
	}
	conn, err := b.ensureConn(ctx)
	if err != nil {
		return err
	}
	handler := func(nm *nats.Msg) {
		if !b.beginCallback() {
			return
		}
		defer b.wg.Done()
		b.dispatch(ctx, conn, topic, nm, fn)
	}
	var sub subscription
	if b.cfg.group != "" {
		sub, err = conn.QueueSubscribe(topic, b.cfg.group, handler)
	} else {
		sub, err = conn.Subscribe(topic, handler)
	}
	if err != nil {
		return fmt.Errorf("natsbroker: subscribe %s: %w", topic, err)
	}

	b.mu.Lock()
	if b.draining || b.closed {
		b.mu.Unlock()
		return sub.Unsubscribe()
	}
	b.subs = append(b.subs, sub)
	b.mu.Unlock()

	select {
	case <-b.serveEnd:
		return nil
	case <-ctx.Done():
		b.mu.Lock()
		if b.draining || b.closed {
			b.mu.Unlock()
			return nil
		}
		for i, s := range b.subs {
			if s == sub {
				b.subs = append(b.subs[:i], b.subs[i+1:]...)
				break
			}
		}
		b.mu.Unlock()
		return sub.Unsubscribe()
	}
}

func (b *Broker) dispatch(
	ctx context.Context,
	conn connIface,
	topic string,
	nm *nats.Msg,
	fn func(context.Context, spi.Message) error,
) {
	msg := fromNATSMsg(topic, nm)
	if b.cfg.inbox != nil && msg.IdempotencyKey != "" {
		dup, err := b.cfg.inbox.MarkSeen(ctx, msg.IdempotencyKey)
		if err != nil {
			b.handlePoison(ctx, conn, msg, fmt.Errorf("natsbroker: inbox check: %w", err))
			return
		}
		if dup {
			return
		}
	}

	var handlerErr error
	defer func() {
		if rec := recover(); rec != nil {
			b.cfg.logger.ErrorContext(ctx, "nats handler panic",
				"topic", topic, "idempotency_key", msg.IdempotencyKey, "panic", rec, "stack", string(debug.Stack()))
			pErr := fmt.Errorf("natsbroker: handler panicked on topic %s", topic)
			b.releaseInboxOnRetry(ctx, msg.IdempotencyKey)
			b.handlePoison(ctx, conn, msg, pErr)
		}
	}()
	inv := func(ctx context.Context, _ *spi.CallMeta, v any) (any, error) {
		return nil, fn(ctx, v.(spi.Message))
	}
	handlerErr = b.invoke(ctx, msg, inv, msg)
	if handlerErr != nil {
		b.releaseInboxOnRetry(ctx, msg.IdempotencyKey)
		b.handlePoison(ctx, conn, msg, handlerErr)
	}
}

func (b *Broker) releaseInboxOnRetry(ctx context.Context, key string) {
	if b.cfg.dlqTopic == "" && b.cfg.inbox != nil && key != "" {
		_ = b.cfg.inbox.Delete(ctx, key)
	}
}

func (b *Broker) deadLetter(msg spi.Message, cause error) *nats.Msg {
	dlqMsg := &nats.Msg{
		Subject: b.cfg.dlqTopic,
		Data:    msg.Payload,
		Header:  make(nats.Header, len(msg.Headers)+3),
	}
	for k, v := range msg.Headers {
		// Carry event metadata, never the source stream's deduplication or rollup directives.
		if !strings.HasPrefix(strings.ToLower(k), "nats-") {
			dlqMsg.Header.Set(k, v)
		}
	}
	dlqMsg.Header.Set("X-Original-Topic", msg.Topic)
	if msg.IdempotencyKey != "" {
		dlqMsg.Header.Set("ce-idempotencykey", msg.IdempotencyKey)
	}
	summary, _, _ := strings.Cut(cause.Error(), "\n")
	summary, _, _ = strings.Cut(summary, "\r")
	dlqMsg.Header.Set("X-Poison-Error", summary)
	return dlqMsg
}

func (b *Broker) handlePoison(ctx context.Context, conn connIface, msg spi.Message, cause error) {
	if b.cfg.dlqTopic != "" && conn != nil {
		if err := conn.PublishMsg(b.deadLetter(msg, cause)); err != nil {
			b.cfg.logger.ErrorContext(ctx, "nats dlq publish failed", "dlq", b.cfg.dlqTopic, "error", err)
		}
	}
	if b.cfg.onPoison != nil {
		b.cfg.onPoison(ctx, msg, cause)
	}
}

func headerGet(h nats.Header, keys ...string) string {
	for _, k := range keys {
		if vals := h[k]; len(vals) > 0 && vals[0] != "" {
			return vals[0]
		}
		if v := h.Get(k); v != "" {
			return v
		}
	}
	return ""
}

func fromNATSMsg(topic string, nm *nats.Msg) spi.Message {
	hdrs := make(map[string]string, len(nm.Header))
	for k := range nm.Header {
		hdrs[k] = nm.Header.Get(k)
	}
	eventTime, _ := time.Parse(time.RFC3339Nano, headerGet(nm.Header, "ce-time"))
	return spi.Message{
		ID:             headerGet(nm.Header, "ce-id"),
		Source:         headerGet(nm.Header, "ce-source"),
		Type:           headerGet(nm.Header, "ce-type"),
		Subject:        headerGet(nm.Header, "ce-subject"),
		Time:           eventTime,
		ContentType:    headerGet(nm.Header, "content-type", "ce-datacontenttype"),
		TraceParent:    headerGet(nm.Header, "traceparent", "Traceparent"),
		Topic:          topic,
		Key:            headerGet(nm.Header, HeaderMessageKey),
		IdempotencyKey: headerGet(nm.Header, "ce-idempotencykey", HeaderIdempotencyKey),
		Headers:        hdrs,
		Payload:        append([]byte(nil), nm.Data...),
	}
}

// Pair every new subscription with Drain under the same lock.
func (b *Broker) begin() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.draining || b.closed {
		return false
	}
	b.wg.Add(1)
	return true
}

// Admit callbacks delivered while Drain is flushing buffered subscriptions.
func (b *Broker) beginCallback() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return false
	}
	b.wg.Add(1)
	return true
}

func (b *Broker) isDraining() bool {
	select {
	case <-b.serveEnd:
		return true
	default:
		return false
	}
}

func (b *Broker) ensureConn(ctx context.Context) (connIface, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.draining || b.closed {
		return nil, errors.New("natsbroker: broker closed")
	}
	if b.conn == nil {
		nc, err := nats.Connect(b.cfg.url, b.cfg.natsOpts...)
		if err != nil {
			return nil, fmt.Errorf("natsbroker: connect: %w", err)
		}
		b.conn = natsConnAdapter{nc: nc}
	}
	if cfg := b.cfg.stream; cfg != nil && b.js == nil {
		client, ok := b.conn.(natsConnAdapter)
		if !ok {
			return nil, errors.New("natsbroker: native NATS connection required")
		}
		js, err := cfg.open(ctx, client.nc)
		if err != nil {
			if b.cfg.conn == nil {
				b.conn.Close()
				b.conn = nil
			}
			return nil, fmt.Errorf("natsbroker: open stream %s: %w", cfg.name, err)
		}
		b.js = js
	}
	return b.conn, nil
}

func isSensitiveHeader(k string) bool {
	switch k {
	case "authorization", "cookie", "proxy-authorization", "x-api-key", "baggage":
		return true
	default:
		return false
	}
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
