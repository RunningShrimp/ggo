package natsbroker

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func TestJetStreamOptionsAndNativeHandles(t *testing.T) {
	var _ spi.DeliverySubscriber = (*Broker)(nil)
	for _, tc := range []struct {
		name string
		opt  Option
	}{
		{"nil", WithJetStream(nil)},
		{"missing stream", WithJetStream()},
		{"invalid stream", WithJetStream(WithStream("bad.name", "orders"))},
		{"empty subject", WithJetStream(WithStream("orders", ""))},
		{"infinite retries", WithJetStream(WithStream("orders", "orders"), WithMaxDeliver(-1))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := New(tc.opt); err == nil {
				t.Fatal("expected invalid option")
			}
		})
	}
	b, err := New(WithJetStream(WithStream("orders", "orders"), WithMaxDeliver(3)))
	if err != nil {
		t.Fatal(err)
	}
	if b.Conn() != nil || b.JetStream() != nil {
		t.Fatal("uninitialized native handles exposed")
	}
	for _, opt := range []spi.SubscribeOption{nil, spi.WithConsumerGroup(""), spi.WithPrefetch(0), spi.WithConcurrency(-1)} {
		if err = b.SubscribeDelivery(t.Context(), "orders", func(context.Context, spi.Delivery) error { return nil }, opt); err == nil {
			t.Fatal("invalid subscription option accepted")
		}
	}
	core, err := New(withConn(newFakeConn()))
	if err != nil {
		t.Fatal(err)
	}
	if core.Conn() != nil || core.JetStream() != nil {
		t.Fatal("test stub exposed")
	}
	if err = core.SubscribeDelivery(t.Context(), "orders", func(context.Context, spi.Delivery) error { return nil }); err == nil {
		t.Fatal("explicit settlement accepted without JetStream")
	}
}

func TestCloudEventsRoundTrip(t *testing.T) {
	fc := newFakeConn()
	b, err := New(withConn(fc))
	if err != nil {
		t.Fatal(err)
	}
	msg := spi.Message{Topic: "orders", Key: "k", IdempotencyKey: "i", TraceParent: "parent", ID: "id", Source: "/svc", Type: "order.created", Subject: "item", Time: time.Now().UTC(), ContentType: "application/json", Headers: map[string]string{"X-Foo": "bar"}, Payload: []byte("data")}
	if err = b.Publish(t.Context(), msg); err != nil {
		t.Fatal(err)
	}
	raw := fc.pubMsgs[0]
	for k, v := range map[string]string{
		"ce-specversion":    "1.0",
		"ce-id":             "id",
		"ce-source":         "/svc",
		"ce-type":           "order.created",
		"ce-subject":        "item",
		"ce-time":           msg.Time.Format(time.RFC3339Nano),
		"content-type":      "application/json",
		"ce-idempotencykey": "i",
		"traceparent":       "parent",
	} {
		if got := raw.Header.Get(k); got != v {
			t.Fatalf("%s = %q want %q", k, got, v)
		}
	}
	if raw.Header.Get(HeaderIdempotencyKey) != "" || raw.Header.Get("ce-datacontenttype") != "" {
		t.Fatalf("expected canonical Kafka-aligned headers only, got %+v", raw.Header)
	}
	// Verify legacy header fallback reads remain compatible.
	legacyCompat := fromNATSMsg("orders", &nats.Msg{Header: nats.Header{
		HeaderIdempotencyKey: {"legacy-idem"},
		"ce-datacontenttype": {"text/plain"},
	}})
	if legacyCompat.IdempotencyKey != "legacy-idem" || legacyCompat.ContentType != "text/plain" {
		t.Fatalf("legacy header fallback failed: %+v", legacyCompat)
	}
	got := fromNATSMsg(msg.Topic, raw)
	if got.ID != msg.ID || got.Source != msg.Source || got.Type != msg.Type || got.Subject != msg.Subject || !got.Time.Equal(msg.Time) || got.ContentType != msg.ContentType || got.TraceParent != msg.TraceParent || got.IdempotencyKey != msg.IdempotencyKey || got.Key != msg.Key || got.Headers["X-Foo"] != "bar" || string(got.Payload) != "data" {
		t.Fatalf("incomplete round trip: %+v", got)
	}
	if len(msg.Headers) != 1 {
		t.Fatal("caller headers mutated")
	}
	if err = b.Publish(t.Context(), spi.Message{Topic: "legacy"}); err != nil {
		t.Fatal(err)
	}
	legacy := fromNATSMsg("legacy", fc.pubMsgs[1])
	if legacy.ID == "" || legacy.Type == "" || legacy.Source == "" || legacy.Time.IsZero() {
		t.Fatalf("missing default attributes: %+v", legacy)
	}
}

type probeMsg struct {
	jetstream.Msg
	ack, nak, term atomic.Int32
	delivered      uint64
}

func (m *probeMsg) Ack() error  { m.ack.Add(1); return nil }
func (m *probeMsg) Nak() error  { m.nak.Add(1); return nil }
func (m *probeMsg) Term() error { m.term.Add(1); return nil }
func (m *probeMsg) Metadata() (*jetstream.MsgMetadata, error) {
	return &jetstream.MsgMetadata{NumDelivered: m.delivered}, nil
}

func TestDeliverySettlesOnce(t *testing.T) {
	for _, action := range []string{"ack", "nak", "term"} {
		t.Run(action, func(t *testing.T) {
			raw := new(probeMsg)
			var d spi.Delivery = &jsDelivery{raw: raw}
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := d.Ack(ctx); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled ack = %v", err)
			}
			if err := d.Nack(ctx, false); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled nack = %v", err)
			}
			var wg sync.WaitGroup
			for range 32 {
				wg.Go(func() {
					defer func() {
						if r := recover(); r != nil {
							t.Errorf("settle panic: %v", r)
						}
					}()
					var err error
					if action == "ack" {
						err = d.Ack(t.Context())
					} else {
						err = d.Nack(t.Context(), action == "nak")
					}
					if err != nil {
						t.Errorf("settle: %v", err)
					}
				})
			}
			wg.Wait()
			if raw.ack.Load()+raw.nak.Load()+raw.term.Load() != 1 || map[string]int32{"ack": raw.ack.Load(), "nak": raw.nak.Load(), "term": raw.term.Load()}[action] != 1 {
				t.Fatalf("ack=%d nak=%d term=%d", raw.ack.Load(), raw.nak.Load(), raw.term.Load())
			}
		})
	}
}

type probeJS struct {
	jetstream.JetStream
	dlq         *nats.Msg
	fail        error
	consumerCfg jetstream.ConsumerConfig
	consumer    jetstream.Consumer
}

func (s *probeJS) PublishMsg(_ context.Context, m *nats.Msg, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	s.dlq = m
	return &jetstream.PubAck{}, s.fail
}
func (s *probeJS) CreateOrUpdateConsumer(_ context.Context, _ string, c jetstream.ConsumerConfig) (jetstream.Consumer, error) {
	s.consumerCfg = c
	return s.consumer, s.fail
}
func (m *probeMsg) Subject() string { return "orders" }
func (m *probeMsg) Data() []byte    { return []byte("bad") }
func (m *probeMsg) Headers() nats.Header {
	return nats.Header{"traceparent": {"parent"}, HeaderIdempotencyKey: {"key"}}
}

func TestNATSJetStreamDurableAckNack(t *testing.T) {
	stop := errors.New("stop at consumer creation")
	js := &probeJS{fail: stop}
	b, err := New(withConn(newFakeConn()), WithJetStream(WithStream("ORDERS", "orders"), WithMaxDeliver(3)))
	if err != nil {
		t.Fatal(err)
	}
	b.js = js
	err = b.SubscribeDelivery(t.Context(), "orders", func(context.Context, spi.Delivery) error { return nil }, spi.WithConsumerGroup("billing"), spi.WithPrefetch(8))
	cfg := js.consumerCfg
	if !errors.Is(err, stop) || cfg.Durable != "billing" || cfg.MaxDeliver != 3 || cfg.FilterSubject != "orders" || cfg.AckPolicy != jetstream.AckExplicitPolicy || cfg.MaxAckPending != 8 {
		t.Fatalf("consumer: %+v err=%v", cfg, err)
	}
	for _, retry := range []bool{false, true} {
		raw := new(probeMsg)
		err = b.dispatchJS(t.Context(), raw, func(ctx context.Context, m *spi.CallMeta, v any) (any, error) {
			d := v.(spi.Delivery)
			if d.Message().TraceParent != "parent" || m.Transport != "mq" || m.Operation != "orders" {
				t.Fatal("message metadata missing")
			}
			if retry {
				return nil, d.Nack(ctx, true)
			}
			return nil, d.Ack(ctx)
		}, false)
		if err != nil || retry && raw.nak.Load() != 1 || !retry && raw.ack.Load() != 1 {
			t.Fatalf("retry=%v ack=%v nak=%v err=%v", retry, raw.ack.Load(), raw.nak.Load(), err)
		}
	}
}

func TestNATSJetStreamPoisonMessageTerminatedToDLQ(t *testing.T) {
	for _, tc := range []struct {
		name             string
		dlq, fail, panic bool
	}{
		{"panic", true, false, true}, {"error", true, false, false}, {"dlq publish failed", true, true, false}, {"no dlq", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			js := new(probeJS)
			if tc.fail {
				js.fail = errors.New("disk full")
			}
			opts := []Option{WithJetStream(WithStream("ORDERS", "orders"))}
			if tc.dlq {
				opts = append(opts, WithDLQTopic("orders.dlq"))
			}
			b, err := New(opts...)
			if err != nil {
				t.Fatal(err)
			}
			b.js = js
			raw := &probeMsg{delivered: 5}
			err = b.dispatchJS(t.Context(), raw, func(ctx context.Context, m *spi.CallMeta, v any) (any, error) {
				if tc.panic {
					panic("poison")
				}
				return nil, errors.New("poison")
			}, true)
			if tc.fail && !errors.Is(err, js.fail) || !tc.fail && err != nil {
				t.Fatalf("got err %v", err)
			}
			if tc.dlq && (js.dlq == nil || js.dlq.Subject != "orders.dlq" || js.dlq.Header.Get("X-Original-Topic") != "orders" || string(js.dlq.Data) != "bad") {
				t.Fatalf("wrong DLQ message %+v", js.dlq)
			}
			if tc.dlq && !tc.fail {
				if raw.term.Load() != 1 || raw.nak.Load() != 0 {
					t.Fatal("failed to terminate poison after DLQ confirmation")
				}
			} else if raw.term.Load() != 0 || raw.nak.Load() != 1 {
				t.Fatal("terminated without DLQ confirmation")
			}
		})
	}
}

func TestJetStreamDLQCannotReusePublishDirectives(t *testing.T) {
	b, err := New(WithJetStream(WithStream("orders", "orders")), WithDLQTopic("orders.dead"))
	if err != nil {
		t.Fatal(err)
	}
	m := b.deadLetter(spi.Message{
		Topic: "orders", Headers: map[string]string{jetstream.MsgIDHeader: "consumed", jetstream.ExpectedStreamHeader: "ORDERS", jetstream.MsgRollup: "all", "ce-id": "preserve"},
	}, errors.New("refused\r\nNats-Rollup: all"))
	if m.Header.Get(jetstream.MsgIDHeader) != "" || m.Header.Get(jetstream.ExpectedStreamHeader) != "" || m.Header.Get(jetstream.MsgRollup) != "" || m.Header.Get("ce-id") != "preserve" || strings.ContainsAny(m.Header.Get("X-Poison-Error"), "\r\n") {
		t.Fatalf("unsafe DLQ headers: %+v", m.Header)
	}
}

func TestJetStreamAutomaticSubscriptionAndRetry(t *testing.T) {
	inbox, err := NewMemoryInbox()
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(WithJetStream(WithStream("orders", "orders")), WithInbox(inbox))
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	h := func(ctx context.Context, meta *spi.CallMeta, in any) (any, error) {
		if in.(spi.Message).Topic != "orders" {
			t.Fatal("wrong payload")
		}
		calls++
		if calls == 1 {
			return nil, errors.New("retry")
		}
		return nil, nil
	}
	for i := range 3 {
		raw := new(probeMsg)
		if err = b.dispatchJS(t.Context(), raw, h, true); err != nil {
			t.Fatal(err)
		}
		if i == 0 && raw.nak.Load() != 1 || i > 0 && raw.ack.Load() != 1 {
			t.Fatal("missing automatic settlement")
		}
	}
	if calls != 2 {
		t.Fatalf("got %d attempts, want one retry and one duplicate suppressed", calls)
	}
}

func TestJetStreamAlreadySettledCannotBeSentToDLQ(t *testing.T) {
	b, err := New(WithJetStream(WithStream("orders", "orders")), WithDLQTopic("orders.dead"))
	if err != nil {
		t.Fatal(err)
	}
	js := new(probeJS)
	b.js = js
	raw := &probeMsg{delivered: 5}
	cause := errors.New("post-ack handler error")
	err = b.dispatchJS(t.Context(), raw, func(ctx context.Context, _ *spi.CallMeta, v any) (any, error) {
		if err := v.(spi.Delivery).Ack(ctx); err != nil {
			t.Fatal(err)
		}
		return nil, cause
	}, false)
	if err != nil || js.dlq != nil || raw.ack.Load() != 1 {
		t.Fatalf("err=%v dlq=%+v ack=%d", err, js.dlq, raw.ack.Load())
	}
}

func TestJetStreamExplicitNackAndReturnErrDoesNotCrashConsumer(t *testing.T) {
	b, err := New(WithJetStream(WithStream("orders", "orders"), WithMaxDeliver(3)), WithDLQTopic("orders.dead"))
	if err != nil {
		t.Fatal(err)
	}
	js := new(probeJS)
	b.js = js
	raw := &probeMsg{delivered: 1}
	err = b.dispatchJS(t.Context(), raw, func(ctx context.Context, _ *spi.CallMeta, v any) (any, error) {
		if nackErr := v.(spi.Delivery).Nack(ctx, true); nackErr != nil {
			t.Fatal(nackErr)
		}
		return nil, errors.New("transient failure")
	}, false)
	if err != nil || js.dlq != nil || raw.nak.Load() != 1 || raw.term.Load() != 0 {
		t.Fatalf("err=%v dlq=%+v nak=%d term=%d", err, js.dlq, raw.nak.Load(), raw.term.Load())
	}
}

func TestJetStreamRetriesUntilMaxDeliverBeforeDLQ(t *testing.T) {
	b, err := New(WithJetStream(WithStream("orders", "orders"), WithMaxDeliver(3)), WithDLQTopic("orders.dead"))
	if err != nil {
		t.Fatal(err)
	}
	js := new(probeJS)
	b.js = js
	for _, delivered := range []uint64{1, 2} {
		raw := &probeMsg{delivered: delivered}
		err = b.dispatchJS(t.Context(), raw, func(context.Context, *spi.CallMeta, any) (any, error) {
			return nil, errors.New("transient")
		}, false)
		if err != nil || js.dlq != nil || raw.nak.Load() != 1 || raw.term.Load() != 0 {
			t.Fatalf("delivered=%d: err=%v dlq=%+v nak=%d term=%d", delivered, err, js.dlq, raw.nak.Load(), raw.term.Load())
		}
	}
	final := &probeMsg{delivered: 3}
	err = b.dispatchJS(t.Context(), final, func(context.Context, *spi.CallMeta, any) (any, error) {
		return nil, errors.New("permanent")
	}, false)
	if err != nil || js.dlq == nil || final.term.Load() != 1 || final.nak.Load() != 0 {
		t.Fatalf("final: err=%v dlq=%+v term=%d nak=%d", err, js.dlq, final.term.Load(), final.nak.Load())
	}
	// Explicit non-requeue Nack routes to DLQ + Term even before maxDeliver.
	js.dlq = nil
	rejected := &probeMsg{delivered: 1}
	err = b.dispatchJS(t.Context(), rejected, func(ctx context.Context, _ *spi.CallMeta, v any) (any, error) {
		return nil, v.(spi.Delivery).Nack(ctx, false)
	}, false)
	if err != nil || js.dlq == nil || rejected.term.Load() != 1 || rejected.nak.Load() != 0 {
		t.Fatalf("explicit reject: err=%v dlq=%+v term=%d nak=%d", err, js.dlq, rejected.term.Load(), rejected.nak.Load())
	}
}

type failDeleteInbox struct{ err error }

func (f failDeleteInbox) MarkSeen(context.Context, string) (bool, error) { return false, nil }
func (f failDeleteInbox) Delete(context.Context, string) error           { return f.err }

func TestJetStreamInboxDeleteErrorStillNaks(t *testing.T) {
	delErr := errors.New("inbox delete failed")
	b, err := New(WithJetStream(WithStream("orders", "orders")), WithInbox(failDeleteInbox{err: delErr}))
	if err != nil {
		t.Fatal(err)
	}
	raw := &probeMsg{delivered: 1}
	err = b.dispatchJS(t.Context(), raw, func(context.Context, *spi.CallMeta, any) (any, error) {
		return nil, errors.New("retry")
	}, true)
	if !errors.Is(err, delErr) || raw.nak.Load() != 1 {
		t.Fatalf("err=%v nak=%d", err, raw.nak.Load())
	}
}

type handlerCaptureConsumer struct {
	jetstream.Consumer
	onMsg chan jetstream.MessageHandler
}

func (c handlerCaptureConsumer) Consume(h jetstream.MessageHandler, _ ...jetstream.PullConsumeOpt) (jetstream.ConsumeContext, error) {
	c.onMsg <- h
	return workerProbe{make(chan struct{})}, nil
}

func TestJetStreamCanceledConsumeNaksDroppedMessage(t *testing.T) {
	onMsg := make(chan jetstream.MessageHandler, 1)
	b, err := New(withConn(newFakeConn()), WithJetStream(WithStream("orders", "orders")))
	if err != nil {
		t.Fatal(err)
	}
	b.js = &probeJS{consumer: handlerCaptureConsumer{onMsg: onMsg}}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("subscribe panic: %v", r)
			}
		}()
		done <- b.SubscribeDelivery(ctx, "orders", func(context.Context, spi.Delivery) error { return nil })
	})
	h := <-onMsg
	cancel()
	raw := &probeMsg{delivered: 1}
	h(raw)
	if raw.nak.Load() != 1 {
		t.Fatalf("expected dropped message to be nacked, got nak=%d", raw.nak.Load())
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wg.Wait()
}

func TestJetStreamValidateResolvedOptionsBeforeIO(t *testing.T) {
	reached := errors.New("consumer API called")
	b, err := New(withConn(newFakeConn()), WithJetStream(WithStream("orders")))
	if err != nil {
		t.Fatal(err)
	}
	b.js = &probeJS{fail: reached}
	for _, opt := range []spi.SubscribeOption{
		func(o *spi.SubscribeOptions) error { o.Concurrency = 0; return nil },
		func(o *spi.SubscribeOptions) error { o.Prefetch = -1; return nil },
		spi.WithConsumerGroup("bad.name"),
	} {
		err = b.SubscribeDelivery(t.Context(), "orders", func(context.Context, spi.Delivery) error { return nil }, opt)
		if err == nil || errors.Is(err, reached) {
			t.Error("invalid options reached JetStream")
		}
	}
}

type workerProbe struct{ closed chan struct{} }

func (w workerProbe) Stop()                   { close(w.closed) }
func (w workerProbe) Drain()                  { w.Stop() }
func (w workerProbe) Closed() <-chan struct{} { return w.closed }

type consumerProbe struct {
	jetstream.Consumer
	started chan workerProbe
}

func (c consumerProbe) Consume(_ jetstream.MessageHandler, _ ...jetstream.PullConsumeOpt) (jetstream.ConsumeContext, error) {
	w := workerProbe{make(chan struct{})}
	c.started <- w
	return w, nil
}

func TestJetStreamDrainWithoutCancelingComponent(t *testing.T) {
	started := make(chan workerProbe, 3)
	js := &probeJS{consumer: consumerProbe{started: started}}
	b, err := New(withConn(newFakeConn()), WithJetStream(WithStream("orders")))
	if err != nil {
		t.Fatal(err)
	}
	b.js = js
	comp, cancel := context.WithCancel(t.Context())
	defer cancel()
	ctx, stop := context.WithTimeout(t.Context(), time.Second)
	defer stop()
	done := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() {
			if v := recover(); v != nil {
				done <- errors.New("subscription panic")
			}
		}()
		done <- b.SubscribeDelivery(comp, "orders", func(context.Context, spi.Delivery) error { return nil }, spi.WithConcurrency(3))
	})
	for range 3 {
		select {
		case w := <-started:
			defer func() {
				select {
				case <-w.Closed():
				default:
					t.Error("consumer still active")
				}
			}()
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if err = b.Drain(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case err = <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	wg.Wait()
	if comp.Err() != nil || js.consumerCfg.MaxDeliver != 5 || js.consumerCfg.MaxAckPending != 16 {
		t.Fatal("component canceled prematurely or invalid consumer defaults")
	}
}

type syncBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestJetStreamDispatchPanicLogsStack(t *testing.T) {
	var logs syncBuf
	b, err := New(
		WithJetStream(WithStream("orders", "orders")),
		WithLogger(slog.New(slog.NewJSONHandler(&logs, nil))),
	)
	if err != nil {
		t.Fatal(err)
	}
	raw := &probeMsg{delivered: 1}
	if err := b.dispatchJS(t.Context(), raw, func(context.Context, *spi.CallMeta, any) (any, error) {
		panic("js-boom-detail")
	}, true); err != nil {
		t.Fatal(err)
	}
	out := logs.String()
	if !strings.Contains(out, "js-boom-detail") || !strings.Contains(out, `"stack":`) {
		t.Fatalf("expected panic value and stack in log, got %s", out)
	}
}

type ctxCaptureInbox struct {
	delCtxErr  error
	delHasDead bool
	delCalls   int
}

func (i *ctxCaptureInbox) MarkSeen(context.Context, string) (bool, error) { return false, nil }
func (i *ctxCaptureInbox) Delete(ctx context.Context, _ string) error {
	i.delCalls++
	i.delCtxErr = ctx.Err()
	_, i.delHasDead = ctx.Deadline()
	return nil
}

func TestJetStreamCancelAndDrainCleanInboxAndNakWithoutDLQ(t *testing.T) {
	inbox := &ctxCaptureInbox{}
	js := new(probeJS)
	b, err := New(
		WithJetStream(WithStream("orders", "orders"), WithMaxDeliver(1)),
		WithInbox(inbox),
		WithDLQTopic("orders.dlq"),
	)
	if err != nil {
		t.Fatal(err)
	}
	b.js = js
	ctx, cancel := context.WithCancel(t.Context())
	raw := &probeMsg{delivered: 5}
	err = b.dispatchJS(ctx, raw, func(context.Context, *spi.CallMeta, any) (any, error) {
		cancel()
		return nil, context.Canceled
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if inbox.delCalls != 1 || inbox.delCtxErr != nil || !inbox.delHasDead {
		t.Fatalf("expected Delete with live bounded ctx, got calls=%d err=%v deadline=%v",
			inbox.delCalls, inbox.delCtxErr, inbox.delHasDead)
	}
	if js.dlq != nil || raw.term.Load() != 0 || raw.nak.Load() != 1 {
		t.Fatalf("expected Nak without DLQ/Term on cancel, got dlq=%+v term=%d nak=%d",
			js.dlq, raw.term.Load(), raw.nak.Load())
	}

	// Also verify drain (b.serveEnd closed while ctx is live) never DLQs or Terms.
	b2, err := New(
		WithJetStream(WithStream("orders", "orders"), WithMaxDeliver(1)),
		WithInbox(&ctxCaptureInbox{}),
		WithDLQTopic("orders.dlq"),
	)
	if err != nil {
		t.Fatal(err)
	}
	js2 := new(probeJS)
	b2.js = js2
	raw2 := &probeMsg{delivered: 5}
	err = b2.dispatchJS(t.Context(), raw2, func(context.Context, *spi.CallMeta, any) (any, error) {
		close(b2.serveEnd)
		return nil, errors.New("interrupted by drain")
	}, true)
	if err != nil || js2.dlq != nil || raw2.term.Load() != 0 || raw2.nak.Load() != 1 {
		t.Fatalf("drain path wrong: err=%v dlq=%+v term=%d nak=%d", err, js2.dlq, raw2.term.Load(), raw2.nak.Load())
	}
}

func TestJetStreamTransientDLQFailureDoesNotKillConsume(t *testing.T) {
	onMsg := make(chan jetstream.MessageHandler, 1)
	js := &probeJS{consumer: handlerCaptureConsumer{onMsg: onMsg}}
	b, err := New(
		withConn(newFakeConn()),
		WithJetStream(WithStream("orders", "orders"), WithMaxDeliver(1)),
		WithDLQTopic("orders.dlq"),
	)
	if err != nil {
		t.Fatal(err)
	}
	b.js = js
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
		done <- b.Subscribe(ctx, "orders", func(context.Context, spi.Message) error {
			return errors.New("poison")
		})
	})
	h := <-onMsg
	js.fail = errors.New("temporary dlq outage")
	raw := &probeMsg{delivered: 5}
	h(raw)
	select {
	case err := <-done:
		t.Fatalf("consume exited on transient DLQ publish failure: %v", err)
	case <-time.After(40 * time.Millisecond):
	}
	if raw.nak.Load() != 1 || raw.term.Load() != 0 {
		t.Fatalf("expected nak on failed DLQ publish, got nak=%d term=%d", raw.nak.Load(), raw.term.Load())
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	wg.Wait()
}

func TestJetStreamAutoAckSucceedsAfterContextCanceled(t *testing.T) {
	b, err := New(WithJetStream(WithStream("orders", "orders")))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	raw := &probeMsg{delivered: 1}
	err = b.dispatchJS(ctx, raw, func(context.Context, *spi.CallMeta, any) (any, error) {
		cancel()
		return nil, nil
	}, true)
	if err != nil || raw.ack.Load() != 1 || raw.nak.Load() != 0 {
		t.Fatalf("expected Ack even when ctx canceled as handler returned nil: err=%v ack=%d nak=%d",
			err, raw.ack.Load(), raw.nak.Load())
	}
}

func TestJetStreamMaxDeliverExhaustedLogsAndRecoversOnPoisonPanic(t *testing.T) {
	var logs syncBuf
	js := new(probeJS)
	b, err := New(
		WithJetStream(WithStream("orders", "orders"), WithMaxDeliver(2)),
		WithDLQTopic("orders.dlq"),
		WithLogger(slog.New(slog.NewTextHandler(&logs, nil))),
		WithOnPoison(func(context.Context, spi.Message, error) { panic("poison hook boom") }),
	)
	if err != nil {
		t.Fatal(err)
	}
	b.js = js
	raw := &probeMsg{delivered: 2}
	err = b.dispatchJS(t.Context(), raw, func(context.Context, *spi.CallMeta, any) (any, error) {
		return nil, errors.New("permanent")
	}, true)
	if err != nil || js.dlq == nil || raw.term.Load() != 1 {
		t.Fatalf("onPoison panic blocked DLQ/Term: err=%v dlq=%+v term=%d", err, js.dlq, raw.term.Load())
	}
	if !strings.Contains(logs.String(), "onPoison callback panicked") {
		t.Fatalf("expected onPoison panic logged, got %s", logs.String())
	}

	// Missing DLQ at maxDeliver logs warning about potential drop.
	logs2 := &syncBuf{}
	noDLQ, err := New(
		WithJetStream(WithStream("orders", "orders"), WithMaxDeliver(2)),
		WithLogger(slog.New(slog.NewTextHandler(logs2, nil))),
	)
	if err != nil {
		t.Fatal(err)
	}
	raw2 := &probeMsg{delivered: 2}
	_ = noDLQ.dispatchJS(t.Context(), raw2, func(context.Context, *spi.CallMeta, any) (any, error) {
		return nil, errors.New("permanent")
	}, true)
	if !strings.Contains(logs2.String(), "maxDeliver reached without DLQ") {
		t.Fatalf("expected missing-DLQ maxDeliver log, got %s", logs2.String())
	}
}
