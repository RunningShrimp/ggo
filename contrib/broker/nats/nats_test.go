package natsbroker

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/nats-io/nats.go"
)

type fakeSub struct {
	drain func() error
	unsub func() error
}

func (s *fakeSub) Drain() error {
	if s.drain != nil {
		return s.drain()
	}
	return s.unsub()
}
func (s *fakeSub) Unsubscribe() error { return s.unsub() }

type fakeConn struct {
	mu      sync.Mutex
	subs    map[string][]nats.MsgHandler
	queues  map[string]string
	wg      sync.WaitGroup
	pubMsgs []*nats.Msg
	closed  bool
	flushed bool
}

func newFakeConn() *fakeConn {
	return &fakeConn{
		subs:   make(map[string][]nats.MsgHandler),
		queues: make(map[string]string),
	}
}

func (c *fakeConn) PublishMsg(m *nats.Msg) error {
	c.mu.Lock()
	cp := *m
	cp.Header = make(nats.Header, len(m.Header))
	for k, vals := range m.Header {
		cp.Header[k] = append([]string(nil), vals...)
	}
	cp.Data = append([]byte(nil), m.Data...)
	c.pubMsgs = append(c.pubMsgs, &cp)
	handlers := append([]nats.MsgHandler(nil), c.subs[m.Subject]...)
	c.mu.Unlock()
	c.wg.Go(func() {
		defer func() { _ = recover() }()
		for _, h := range handlers {
			h(&cp)
		}
	})
	return nil
}

func (c *fakeConn) Subscribe(subj string, cb nats.MsgHandler) (subscription, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.subs[subj] = append(c.subs[subj], cb)
	return &fakeSub{unsub: func() error {
		c.mu.Lock()
		delete(c.subs, subj)
		c.mu.Unlock()
		return nil
	}}, nil
}

func (c *fakeConn) QueueSubscribe(subj, queue string, cb nats.MsgHandler) (subscription, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queues[subj] = queue
	c.subs[subj] = append(c.subs[subj], cb)
	return &fakeSub{unsub: func() error {
		c.mu.Lock()
		delete(c.subs, subj)
		c.mu.Unlock()
		return nil
	}}, nil
}

func (c *fakeConn) Flush() error {
	c.mu.Lock()
	c.flushed = true
	c.mu.Unlock()
	return nil
}

func (c *fakeConn) Drain() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	return nil
}

func (c *fakeConn) Close() {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
}

func TestInterfaceCompliance(t *testing.T) {
	var _ spi.Publisher = (*Broker)(nil)
	var _ spi.Subscriber = (*Broker)(nil)
	var _ host.Transport = (*Broker)(nil)
}

func TestNewRejectsNilOption(t *testing.T) {
	if _, err := New(nil); err == nil {
		t.Fatal("expected error for nil option")
	}
}

func TestPublishSubscribeHeadersAndInboxDedup(t *testing.T) {
	fc := newFakeConn()
	inbox, err := NewMemoryInbox(WithMaxEntries(100))
	if err != nil {
		t.Fatalf("NewMemoryInbox: %v", err)
	}
	var poisonMu sync.Mutex
	var poisons []string

	b, err := New(
		withConn(fc),
		WithInbox(inbox),
		WithDLQTopic("orders.dlq"),
		WithOnPoison(func(_ context.Context, msg spi.Message, _ error) {
			poisonMu.Lock()
			poisons = append(poisons, msg.IdempotencyKey)
			poisonMu.Unlock()
		}),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if b.Role() != host.RoleWorker {
		t.Fatalf("expected RoleWorker, got %v", b.Role())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var handled atomic.Int32
	var gotTrace atomic.Value
	subDone := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("subscribe panic: %v", r)
			}
		}()
		subDone <- b.Subscribe(ctx, "orders.created", func(_ context.Context, msg spi.Message) error {
			if msg.IdempotencyKey == "poison-1" {
				panic("handler crash")
			}
			if msg.IdempotencyKey == "fail-1" {
				return errors.New("permanent failure")
			}
			handled.Add(1)
			gotTrace.Store(msg.Headers["traceparent"])
			return nil
		})
	})
	time.Sleep(25 * time.Millisecond)

	msg := spi.Message{
		Topic:          "orders.created",
		IdempotencyKey: "idem-1",
		Headers:        map[string]string{"traceparent": "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"},
		Payload:        []byte(`{"id":"1"}`),
	}
	// Duplicate publish must be processed exactly once.
	if err := b.Publish(ctx, msg); err != nil {
		t.Fatalf("Publish 1: %v", err)
	}
	if err := b.Publish(ctx, msg); err != nil {
		t.Fatalf("Publish 2: %v", err)
	}
	// Poison panic & permanent error go to DLQ/OnPoison.
	if err := b.Publish(ctx, spi.Message{Topic: "orders.created", IdempotencyKey: "poison-1", Payload: []byte("bad")}); err != nil {
		t.Fatalf("Publish poison: %v", err)
	}
	if err := b.Publish(ctx, spi.Message{Topic: "orders.created", IdempotencyKey: "fail-1", Payload: []byte("bad")}); err != nil {
		t.Fatalf("Publish fail: %v", err)
	}

	time.Sleep(80 * time.Millisecond)
	if handled.Load() != 1 {
		t.Fatalf("expected exactly 1 handled delivery, got %d", handled.Load())
	}
	if tr, _ := gotTrace.Load().(string); tr != msg.Headers["traceparent"] {
		t.Fatalf("traceparent lost: got %q", tr)
	}

	poisonMu.Lock()
	gotPoisons := len(poisons)
	poisonMu.Unlock()
	if gotPoisons != 2 {
		t.Fatalf("expected 2 poison callbacks, got %d (%v)", gotPoisons, poisons)
	}

	cancel()
	<-subDone
	wg.Wait()
	fc.wg.Wait()
	if err := b.Drain(context.Background()); err != nil {
		t.Fatalf("Drain: %v", err)
	}
}

func TestMemoryInboxNoStaleDuplicateEntriesOnDeleteAndReinsert(t *testing.T) {
	inbox, err := NewMemoryInbox(WithMaxEntries(2))
	if err != nil {
		t.Fatalf("NewMemoryInbox: %v", err)
	}
	ctx := context.Background()
	_, _ = inbox.MarkSeen(ctx, "a")
	_ = inbox.Delete(ctx, "a")
	_, _ = inbox.MarkSeen(ctx, "b")
	_, _ = inbox.MarkSeen(ctx, "c")
	// With container/list removal on Delete, "a" left no stale node that would evict "b".
	dupB, _ := inbox.MarkSeen(ctx, "b")
	if !dupB {
		t.Fatal("expected b to remain tracked after deleting a and inserting c")
	}
}

func TestDispatchReleasesInboxWhenNoDLQOnRetryableError(t *testing.T) {
	fc := newFakeConn()
	inbox, err := NewMemoryInbox(WithMaxEntries(10))
	if err != nil {
		t.Fatalf("NewMemoryInbox: %v", err)
	}
	b, err := New(withConn(fc), WithInbox(inbox)) // NO DLQ topic
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var attempts atomic.Int32
	done := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("subscribe panic: %v", r)
			}
		}()
		done <- b.Subscribe(ctx, "orders.retry", func(_ context.Context, _ spi.Message) error {
			if attempts.Add(1) == 1 {
				return errors.New("transient error")
			}
			return nil
		})
	})
	time.Sleep(25 * time.Millisecond)

	msg := spi.Message{Topic: "orders.retry", IdempotencyKey: "retry-1", Payload: []byte("ok")}
	_ = b.Publish(ctx, msg)
	time.Sleep(40 * time.Millisecond)
	_ = b.Publish(ctx, msg)
	time.Sleep(40 * time.Millisecond)
	if attempts.Load() != 2 {
		t.Fatalf("expected redelivery retry to succeed (2 attempts), got %d", attempts.Load())
	}
	cancel()
	<-done
	wg.Wait()
	fc.wg.Wait()
}

func TestExtraOptionsNameLoggerAndInboxTTL(t *testing.T) {
	b, err := New(WithName("custom-nats"), WithLogger(slog.Default()))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if b.Name() != "custom-nats" {
		t.Fatalf("Name() = %q, want custom-nats", b.Name())
	}
	in, err := NewMemoryInbox(WithInboxTTL(time.Minute))
	if err != nil || in == nil {
		t.Fatalf("NewMemoryInbox: (%v, %v)", in, err)
	}
}

func TestSPIMiddlewareCrossTransportParity(t *testing.T) {
	if _, err := New(WithInvokerMiddleware(nil)); err == nil {
		t.Fatal("nil middleware accepted")
	}
	stop := errors.New("stop")
	var order string
	var poison error
	b, err := New(WithOnPoison(func(_ context.Context, _ spi.Message, err error) { poison = err }), WithInvokerMiddleware(func(next spi.Invoker) spi.Invoker {
		return func(ctx context.Context, m *spi.CallMeta, in any) (any, error) {
			if m.Transport != "mq" || m.Operation != "events" || m.IdempotencyKey != "id" || m.TraceParent != "parent" || m.Metadata["x-test"] != "ok" {
				t.Errorf("meta %+v", m)
			}
			if _, exists := m.Metadata[":authority"]; exists {
				t.Errorf("expected :-prefixed metadata stripped, got %+v", m.Metadata)
			}
			order += "a"
			defer func() { order += "z" }()
			return next(ctx, m, in)
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	b.dispatch(t.Context(), newFakeConn(), "events", &nats.Msg{Header: nats.Header{"Traceparent": {"parent"}, HeaderIdempotencyKey: {"id"}, "X-Test": {"ok"}, ":authority": {"spoof"}}, Data: []byte("42")}, func(_ context.Context, m spi.Message) error { order += string(m.Payload); return stop })
	if order != "a42z" || !errors.Is(poison, stop) {
		t.Fatalf("%s %v", order, poison)
	}
}

func TestNATSInvokeStripsSensitiveHeadersAndClearsPrincipal(t *testing.T) {
	var gotMeta *spi.CallMeta
	var sawPrincipal bool
	b, err := New(WithInvokerMiddleware(func(next spi.Invoker) spi.Invoker {
		return func(ctx context.Context, m *spi.CallMeta, v any) (any, error) {
			gotMeta = m
			_, sawPrincipal = contract.PrincipalFromContext(ctx)
			return next(ctx, m, v)
		}
	}))
	if err != nil {
		t.Fatal(err)
	}
	ctx := contract.ContextWithPrincipal(t.Context(), contract.Principal{Subject: "spoofed"})
	b.dispatch(ctx, newFakeConn(), "events", &nats.Msg{
		Header: nats.Header{
			"Authorization":       {"Bearer secret"},
			"Cookie":              {"sid=secret"},
			"Proxy-Authorization": {"Basic secret"},
			"X-Api-Key":           {"k-secret"},
			"Baggage":             {"tenant=secret"},
			"X-Ok":                {"yes"},
		},
		Data: []byte("payload"),
	}, func(context.Context, spi.Message) error { return nil })
	if sawPrincipal || gotMeta == nil || gotMeta.HasPrincipal {
		t.Fatalf("ambient principal leaked: saw=%v meta=%+v", sawPrincipal, gotMeta)
	}
	for _, k := range []string{"authorization", "cookie", "proxy-authorization", "x-api-key", "baggage"} {
		if _, exists := gotMeta.Metadata[k]; exists {
			t.Fatalf("CallMeta.Metadata leaked sensitive header %q", k)
		}
	}
	if gotMeta.Metadata["x-ok"] != "yes" {
		t.Fatalf("missing x-ok: %+v", gotMeta.Metadata)
	}
}

type hookConn struct {
	fakeConn
	onSub func(cb nats.MsgHandler) subscription
}

func (c *hookConn) Subscribe(_ string, cb nats.MsgHandler) (subscription, error) {
	return c.onSub(cb), nil
}

func TestNATSDrainAdmitsBufferedCallbacksAndUnsubscribeUnlocksMu(t *testing.T) {
	var handled atomic.Int32
	hc := &hookConn{fakeConn: *newFakeConn()}
	hc.onSub = func(cb nats.MsgHandler) subscription {
		return &fakeSub{
			drain: func() error {
				cb(&nats.Msg{Subject: "buffered", Data: []byte("hi")})
				return nil
			},
			unsub: func() error { return nil },
		}
	}
	b, err := New(withConn(hc))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("subscribe panic: %v", r)
			}
		}()
		done <- b.Subscribe(ctx, "buffered", func(context.Context, spi.Message) error {
			handled.Add(1)
			return nil
		})
	})
	time.Sleep(20 * time.Millisecond)
	if err := b.Drain(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if handled.Load() != 1 {
		t.Fatalf("expected buffered callback admitted during Drain, got %d", handled.Load())
	}

	// Verify Unsubscribe is called without holding b.mu (would deadlock if locked).
	unsubDone := make(chan struct{})
	hc2 := &hookConn{fakeConn: *newFakeConn()}
	var b2 *Broker
	hc2.onSub = func(nats.MsgHandler) subscription {
		return &fakeSub{unsub: func() error {
			if b2.beginCallback() {
				b2.wg.Done()
			}
			close(unsubDone)
			return nil
		}}
	}
	b2, err = New(withConn(hc2))
	if err != nil {
		t.Fatal(err)
	}
	ctx2, cancel2 := context.WithCancel(t.Context())
	subDone2 := make(chan error, 1)
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("subscribe panic: %v", r)
			}
		}()
		subDone2 <- b2.Subscribe(ctx2, "lock-check", func(context.Context, spi.Message) error { return nil })
	})
	time.Sleep(20 * time.Millisecond)
	cancel2()
	select {
	case <-unsubDone:
	case <-time.After(time.Second):
		t.Fatal("Subscribe deadlocked calling Unsubscribe while holding b.mu")
	}
	if err := <-subDone2; err != nil {
		t.Fatal(err)
	}
	wg.Wait()
}

func TestCoreNATSQueueSubscribeWithConsumerGroup(t *testing.T) {
	if _, err := New(WithConsumerGroup(" ")); err == nil {
		t.Fatal("expected blank consumer group rejected")
	}
	fc := newFakeConn()
	b, err := New(withConn(fc), WithConsumerGroup("workers"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("subscribe panic: %v", r)
			}
		}()
		done <- b.Subscribe(ctx, "jobs.run", func(context.Context, spi.Message) error { return nil })
	})
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		fc.mu.Lock()
		q := fc.queues["jobs.run"]
		fc.mu.Unlock()
		if q == "workers" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	fc.mu.Lock()
	q := fc.queues["jobs.run"]
	fc.mu.Unlock()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if q != "workers" {
		t.Fatalf("expected QueueSubscribe group 'workers', got %q", q)
	}
}
