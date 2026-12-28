// Package natsbroker adapts github.com/nats-io/nats.go to core/spi.Publisher,
// core/spi.Subscriber, and core/host.Transport (RoleWorker) with W3C header
// propagation, Inbox/Outbox idempotent deduplication, DLQ, and panic recovery.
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
	// HeaderIdempotencyKey carries the deduplication key in NATS message headers.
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
	Flush() error
	Drain() error
	Close()
}

type natsConnAdapter struct {
	nc *nats.Conn
}

func (a natsConnAdapter) PublishMsg(m *nats.Msg) error { return a.nc.PublishMsg(m) }
func (a natsConnAdapter) Subscribe(subj string, cb nats.MsgHandler) (subscription, error) {
	return a.nc.Subscribe(subj, cb)
}
func (a natsConnAdapter) Flush() error { return a.nc.Flush() }
func (a natsConnAdapter) Drain() error { return a.nc.Drain() }
func (a natsConnAdapter) Close()       { a.nc.Close() }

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

func WithMaxEntries(n int) InboxOption {
	return func(c *inboxConfig) error {
		if n <= 0 {
			return errors.New("natsbroker: maxEntries must be positive")
		}
		c.maxEntries = n
		return nil
	}
}

func WithInboxTTL(d time.Duration) InboxOption {
	return func(c *inboxConfig) error {
		if d <= 0 {
			return errors.New("natsbroker: inbox TTL must be positive")
		}
		c.ttl = d
		return nil
	}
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

func NewMemoryInbox(opts ...InboxOption) (*MemoryInbox, error) {
	cfg := inboxConfig{maxEntries: 10000, ttl: 24 * time.Hour}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("natsbroker: nil inbox option")
		}
		if err := opt(&cfg); err != nil {
			return nil, err
		}
	}
	return &MemoryInbox{
		maxEntries: cfg.maxEntries,
		ttl:        cfg.ttl,
		entries:    make(map[string]*list.Element),
		order:      list.New(),
	}, nil
}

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

func (m *MemoryInbox) Delete(_ context.Context, key string) error {
	m.mu.Lock()
	if elem, ok := m.entries[key]; ok {
		m.order.Remove(elem)
		delete(m.entries, key)
	}
	m.mu.Unlock()
	return nil
}

// OutboxRecord mirrors a row persisted in a transactional Outbox table.
//
// Deprecated: use github.com/RunningShrimp/ggo/kit/outbox.
type OutboxRecord struct {
	ID             string
	Topic          string
	Key            string
	IdempotencyKey string
	Headers        map[string]string
	Payload        []byte
}

// OutboxStore abstracts the SQL transactional outbox table.
//
// Deprecated: use github.com/RunningShrimp/ggo/kit/outbox.
type OutboxStore interface {
	Pending(ctx context.Context, limit int) ([]OutboxRecord, error)
	MarkPublished(ctx context.Context, id string) error
}

// RelayOutbox publishes pending outbox rows and marks each published upon success.
//
// Deprecated: use github.com/RunningShrimp/ggo/kit/outbox.
func RelayOutbox(ctx context.Context, store OutboxStore, pub spi.Publisher, limit int) (int, error) {
	if store == nil || pub == nil {
		return 0, errors.New("natsbroker: store and publisher are required")
	}
	if limit <= 0 {
		limit = 100
	}
	recs, err := store.Pending(ctx, limit)
	if err != nil {
		return 0, fmt.Errorf("natsbroker: fetch pending outbox: %w", err)
	}
	sent := 0
	var failures error
	for _, r := range recs {
		if err := ctx.Err(); err != nil {
			return sent, errors.Join(failures, err)
		}
		err := pub.Publish(ctx, spi.Message{
			ID: r.ID, Topic: r.Topic,
			Key:            r.Key,
			IdempotencyKey: r.IdempotencyKey,
			Headers:        r.Headers,
			Payload:        r.Payload,
		})
		if err != nil {
			failures = errors.Join(failures, fmt.Errorf("natsbroker: publish outbox %s: %w", r.ID, err))
			continue
		}
		ack, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err = store.MarkPublished(ack, r.ID)
		cancel()
		if err != nil {
			failures = errors.Join(failures, fmt.Errorf("natsbroker: mark outbox %s published: %w", r.ID, err))
			continue
		}
		sent++
	}
	return sent, failures
}

// Option configures a NATS Broker.
type Option func(*config) error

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
	url      string
	logger   *slog.Logger
	inbox    Inbox
	dlqTopic string
	onPoison func(ctx context.Context, msg spi.Message, err error)
	conn     connIface
	natsOpts []nats.Option
}

func WithName(name string) Option {
	return func(c *config) error {
		if name == "" {
			return errors.New("natsbroker: name must be non-empty")
		}
		c.name = name
		return nil
	}
}

func WithURL(url string) Option {
	return func(c *config) error {
		if url == "" {
			return errors.New("natsbroker: url must be non-empty")
		}
		c.url = url
		return nil
	}
}

func WithLogger(l *slog.Logger) Option {
	return func(c *config) error {
		if l == nil {
			return errors.New("natsbroker: logger must not be nil")
		}
		c.logger = l
		return nil
	}
}

func WithInbox(in Inbox) Option {
	return func(c *config) error {
		if contract.IsNil(in) {
			return errors.New("natsbroker: inbox must not be nil")
		}
		c.inbox = in
		return nil
	}
}

func WithDLQTopic(topic string) Option {
	return func(c *config) error {
		if topic == "" {
			return errors.New("natsbroker: DLQ topic must be non-empty")
		}
		c.dlqTopic = topic
		return nil
	}
}

func WithOnPoison(fn func(ctx context.Context, msg spi.Message, err error)) Option {
	return func(c *config) error {
		if fn == nil {
			return errors.New("natsbroker: onPoison callback must not be nil")
		}
		c.onPoison = fn
		return nil
	}
}

func WithNATSOptions(opts ...nats.Option) Option {
	return func(c *config) error {
		c.natsOpts = append(c.natsOpts, opts...)
		return nil
	}
}

func WithConn(nc *nats.Conn) Option {
	return func(c *config) error {
		if nc == nil {
			return errors.New("natsbroker: conn must not be nil")
		}
		c.conn = natsConnAdapter{nc: nc}
		return nil
	}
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
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("natsbroker: nil option")
		}
		if err := opt(&cfg); err != nil {
			return nil, err
		}
	}
	return &Broker{cfg: cfg, conn: cfg.conn, serveEnd: make(chan struct{})}, nil
}

func (b *Broker) Name() string             { return b.cfg.name }
func (b *Broker) Role() host.TransportRole { return host.RoleWorker }

func (b *Broker) Bind(ctx context.Context) (host.EndpointAddr, error) {
	if _, err := b.ensureConn(ctx); err != nil {
		return host.EndpointAddr{}, err
	}
	return host.EndpointAddr{Protocol: "nats", Addr: b.cfg.url}, nil
}

func (b *Broker) Serve(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return nil
	case <-b.serveEnd:
		return nil
	}
}

func (b *Broker) Drain(ctx context.Context) error {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		return nil
	}
	b.closed = true
	close(b.serveEnd)
	subs := append([]subscription(nil), b.subs...)
	b.subs = nil
	conn := b.conn
	b.mu.Unlock()

	var errs []error
	for _, s := range subs {
		if err := s.Drain(); err != nil {
			errs = append(errs, fmt.Errorf("natsbroker: drain sub: %w", err))
		}
	}

	done := make(chan struct{})
	go func() {
		b.wg.Wait()
		close(done)
	}()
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
		Header:  make(nats.Header, len(msg.Headers)+2),
	}
	for k, v := range msg.Headers {
		nm.Header.Set(k, v)
	}
	if msg.IdempotencyKey != "" {
		nm.Header.Set(HeaderIdempotencyKey, msg.IdempotencyKey)
	}
	if msg.Key != "" {
		nm.Header.Set(HeaderMessageKey, msg.Key)
	}
	if nm.Header.Get("ce-id") == "" && msg.ID == "" {
		msg.ID = rand.Text()
	}
	if msg.Time.IsZero() && nm.Header.Get("ce-time") == "" {
		msg.Time = time.Now().UTC()
	}
	if !msg.Time.IsZero() {
		nm.Header.Set("ce-time", msg.Time.Format(time.RFC3339Nano))
	}
	nm.Header.Set("ce-specversion", "1.0")
	nm.Header.Set("ce-source", cmp.Or(msg.Source, nm.Header.Get("ce-source"), "/"+b.cfg.name))
	nm.Header.Set("ce-type", cmp.Or(msg.Type, nm.Header.Get("ce-type"), msg.Topic))
	for k, v := range map[string]string{"ce-id": msg.ID, "ce-subject": msg.Subject, "ce-datacontenttype": msg.ContentType, "traceparent": msg.TraceParent} {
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

func (b *Broker) Subscribe(ctx context.Context, topic string, fn func(ctx context.Context, msg spi.Message) error) error {
	if topic == "" || fn == nil {
		return errors.New("natsbroker: topic and handler are required")
	}
	if b.cfg.stream != nil {
		return b.consume(ctx, topic, func(ctx context.Context, _ *spi.CallMeta, v any) (any, error) { return nil, fn(ctx, v.(spi.Message)) }, true)
	}
	conn, err := b.ensureConn(ctx)
	if err != nil {
		return err
	}
	sub, err := conn.Subscribe(topic, func(nm *nats.Msg) {
		if !b.begin() {
			return
		}
		defer b.wg.Done()
		b.dispatch(ctx, conn, topic, nm, fn)
	})
	if err != nil {
		return fmt.Errorf("natsbroker: subscribe %s: %w", topic, err)
	}

	b.mu.Lock()
	if b.closed {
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
		defer b.mu.Unlock()
		if b.closed {
			return nil
		}
		for i, s := range b.subs {
			if s == sub {
				b.subs = append(b.subs[:i], b.subs[i+1:]...)
				break
			}
		}
		return sub.Unsubscribe()
	}
}

func (b *Broker) dispatch(ctx context.Context, conn connIface, topic string, nm *nats.Msg, fn func(context.Context, spi.Message) error) {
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
	handlerErr = b.invoke(ctx, msg, func(ctx context.Context, _ *spi.CallMeta, v any) (any, error) { return nil, fn(ctx, v.(spi.Message)) }, msg)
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
		dlqMsg.Header.Set(HeaderIdempotencyKey, msg.IdempotencyKey)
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

func fromNATSMsg(topic string, nm *nats.Msg) spi.Message {
	hdrs := make(map[string]string, len(nm.Header))
	for k := range nm.Header {
		hdrs[k] = nm.Header.Get(k)
	}
	eventTime, _ := time.Parse(time.RFC3339Nano, hdrs["ce-time"])
	return spi.Message{
		ID: hdrs["ce-id"], Source: hdrs["ce-source"], Type: hdrs["ce-type"], Subject: hdrs["ce-subject"],
		Time: eventTime, ContentType: hdrs["ce-datacontenttype"], TraceParent: cmp.Or(hdrs["traceparent"], hdrs["Traceparent"]),
		Topic:          topic,
		Key:            nm.Header.Get(HeaderMessageKey),
		IdempotencyKey: nm.Header.Get(HeaderIdempotencyKey),
		Headers:        hdrs,
		Payload:        append([]byte(nil), nm.Data...),
	}
}

// Pair every callback or subscription with Drain under the same lock.
func (b *Broker) begin() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return false
	}
	b.wg.Add(1)
	return true
}

func (b *Broker) ensureConn(ctx context.Context) (connIface, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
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

func (b *Broker) invoke(ctx context.Context, msg spi.Message, fn spi.Invoker, req any) error {
	fields := make(map[string]string, len(msg.Headers))
	for k, v := range msg.Headers {
		if strings.HasPrefix(k, ":") {
			continue
		}
		fields[strings.ToLower(k)] = v
	}
	m := &spi.CallMeta{Transport: "mq", Operation: msg.Topic, Metadata: fields, IdempotencyKey: msg.IdempotencyKey, TraceParent: fields["traceparent"]}
	if msg.TraceParent != "" {
		m.TraceParent = msg.TraceParent
	}
	m.Principal, m.HasPrincipal = contract.PrincipalFromContext(ctx)
	_, err := spi.Chain(fn, b.cfg.invokers...)(ctx, m, req)
	return err
}
