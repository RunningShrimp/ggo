package watermillbroker

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
	"github.com/ThreeDotsLabs/watermill/message"
	"github.com/ThreeDotsLabs/watermill/pubsub/gochannel"
)

func TestBroker(t *testing.T) {
	bus := gochannel.NewGoChannel(gochannel.Config{Persistent: true}, nil)
	t.Cleanup(func() {
		if err := bus.Close(); err != nil {
			t.Error(err)
		}
	})
	b, err := New(WithPublisher(bus), WithSubscriber(bus))
	if err != nil {
		t.Fatal(err)
	}
	if b.Publisher() != bus || b.Subscriber() != bus {
		t.Fatal("native handle lost")
	}
	spitest.TestBroker(t, func(*testing.T) (spi.Publisher, spi.Subscriber) { return b, b })
	spitest.TestComponentLifecycle(t, func(*testing.T) host.Component { return b.AsWorkerTransport() })
}

func TestWatermillCloudEventsRoundTrip(t *testing.T) {
	msg := spi.Message{Topic: "orders", Key: "k", ID: "event", Type: "order.created", Subject: "product", Time: time.Now().UTC(), ContentType: "application/json", TraceParent: "parent", IdempotencyKey: "idem", Payload: []byte("payload"), Headers: map[string]string{"X-Zone": "east", "baggage": "ggo.swimlane=red", "ce-dataschema": "urn:order"}}
	wm, err := ToWatermillMessage(msg, "/orders")
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"ce-specversion": "1.0", "ce-id": "event", "ce-source": "/orders", "ce-type": "order.created", "ce-subject": "product", "ce-time": msg.Time.Format(time.RFC3339Nano), "traceparent": "parent", "ce-idempotencykey": "idem", "content-type": "application/json", "ce-dataschema": "urn:order"} {
		if wm.Metadata.Get(k) != v {
			t.Errorf("metadata %s=%q want %q", k, wm.Metadata.Get(k), v)
		}
	}
	msg.Headers["X-Zone"] = "changed"
	msg.Payload[0] = 'x'
	out := FromWatermillMessage("orders", wm)
	wm.Metadata.Set("X-Zone", "mutated")
	wm.Payload[1] = 'y'
	if out.ID != msg.ID || out.Source != "/orders" || out.Topic != msg.Topic || out.Key != msg.Key || out.Subject != msg.Subject || out.Type != msg.Type || !out.Time.Equal(msg.Time) || out.TraceParent != msg.TraceParent || out.IdempotencyKey != msg.IdempotencyKey || out.ContentType != msg.ContentType || out.Headers["X-Zone"] != "east" || out.Headers["baggage"] != "ggo.swimlane=red" || string(out.Payload) != "payload" {
		t.Fatalf("round trip: %+v", out)
	}
	if _, err := ToWatermillMessage(spi.Message{}, ""); err == nil {
		t.Fatal("missing CloudEvents attributes accepted")
	}
}

type subProbe struct {
	input chan *message.Message
	ready chan context.Context
}

func (s *subProbe) Subscribe(ctx context.Context, _ string) (<-chan *message.Message, error) {
	if s.ready != nil {
		s.ready <- ctx
	}
	return s.input, nil
}
func (s *subProbe) Close() error { return nil }

func dispatch(t *testing.T, handler func(context.Context, spi.Delivery) error, opts ...Option) *message.Message {
	t.Helper()
	wm := message.NewMessage("id", []byte("data"))
	in := make(chan *message.Message, 1)
	in <- wm
	close(in)
	b, err := New(append(opts, WithSubscriber(&subProbe{input: in}))...)
	if err != nil {
		t.Fatal(err)
	}
	if err = b.SubscribeDelivery(t.Context(), "orders", handler); err != nil {
		t.Fatal(err)
	}
	return wm
}

func TestWatermillHandlerPanicTriggersNack(t *testing.T) {
	for _, tc := range []struct {
		name    string
		handler func(context.Context, spi.Delivery) error
	}{
		{"panic", func(context.Context, spi.Delivery) error { panic("boom") }},
		{"error", func(context.Context, spi.Delivery) error { return errors.New("bad") }},
		{"forgot", func(context.Context, spi.Delivery) error { return nil }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var log bytes.Buffer
			wm := dispatch(t, tc.handler, WithLogger(slog.New(slog.NewTextHandler(&log, nil))))
			select {
			case <-wm.Nacked():
			default:
				t.Fatal("missing Nack")
			}
			if tc.name == "panic" && !strings.Contains(log.String(), "stack") {
				t.Fatal("missing panic stack")
			}
		})
	}
}

func TestWatermillDeliveryDoubleAckIdempotent(t *testing.T) {
	wm := dispatch(t, func(ctx context.Context, d spi.Delivery) error {
		closed, cancel := context.WithCancel(ctx)
		cancel()
		if err := d.Nack(closed, true); !errors.Is(err, context.Canceled) {
			t.Errorf("canceled nack: %v", err)
		}
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				if err := d.Ack(ctx); err != nil {
					t.Error(err)
				}
			})
		}
		wg.Wait()
		return d.Nack(ctx, true)
	})
	select {
	case <-wm.Acked():
	default:
		t.Fatal("not acknowledged")
	}
	select {
	case <-wm.Nacked():
		t.Fatal("double settled")
	default:
	}
}

type pubProbe struct {
	err   error
	topic string
	sent  *message.Message
}

func (p *pubProbe) Publish(topic string, ms ...*message.Message) error {
	p.topic = topic
	p.sent = ms[0]
	return p.err
}
func (p *pubProbe) Close() error { return nil }

func TestWatermillDLQOnlyAcknowledgesStoredMessage(t *testing.T) {
	for _, success := range []bool{true, false} {
		p := new(pubProbe)
		if !success {
			p.err = errors.New("full")
		}
		wm := dispatch(t, func(context.Context, spi.Delivery) error { panic("bad") }, WithDLQPublisher(p, "dead"))
		if p.topic != "dead" || p.sent == wm || string(p.sent.Payload) != "data" {
			t.Fatalf("DLQ: %+v", p)
		}
		select {
		case <-wm.Acked():
			if !success {
				t.Fatal("ack despite failed DLQ")
			}
		case <-wm.Nacked():
			if success {
				t.Fatal("requeued after dead letter")
			}
		default:
			t.Fatal("no settlement")
		}
	}
}
func TestWatermillDrainStopsPullBeforeWaiting(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 2*time.Second)
	defer stop()
	in := make(chan *message.Message, 1)
	raw := message.NewMessage("abc", nil)
	in <- raw
	ready := make(chan context.Context, 1)
	b, err := New(WithName("events"), WithDrainTimeout(time.Second), WithSubscriber(&subProbe{input: in, ready: ready}))
	if err != nil {
		t.Fatal(err)
	}
	w := b.AsWorkerTransport()
	serve := make(chan error, 1)
	go func() { serve <- w.Serve(ctx) }()
	started := make(chan struct{})
	release := make(chan struct{})
	sub := make(chan error, 1)
	go func() {
		sub <- b.Subscribe(ctx, "orders", func(handlerCtx context.Context, _ spi.Message) error {
			close(started)
			select {
			case <-release:
				return handlerCtx.Err()
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	pull := <-ready
	drain := make(chan error, 1)
	go func() { drain <- w.Drain(ctx) }()
	select {
	case <-pull.Done():
	case <-ctx.Done():
		t.Fatal("pull context remains live")
	}
	select {
	case err := <-drain:
		t.Fatalf("premature drain: %v", err)
	default:
	}
	close(release)
	for _, ch := range []chan error{sub, drain, serve} {
		select {
		case err := <-ch:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	select {
	case <-raw.Acked():
	default:
		t.Fatal("in-flight handler did not finish")
	}
}

func TestWatermillValidation(t *testing.T) {
	var p *pubProbe
	for _, opt := range []Option{nil, WithName(""), WithDefaultSource(""), WithDrainTimeout(0), WithLogger(nil), WithSubscriber((*subProbe)(nil)), WithPublisher(p), WithDLQPublisher(nil, "dead")} {
		if _, err := New(WithPublisher(new(pubProbe)), opt); err == nil {
			t.Fatal("invalid option accepted")
		}
	}
	if _, err := New(); err == nil {
		t.Fatal("empty broker accepted")
	}
}

func TestSQLOutboxBridgeUsesCallerTransaction(t *testing.T) {
	for _, opts := range [][]SQLBridgeOption{nil, {nil}, {WithSQLExecutor((*sql.Tx)(nil))}} {
		if _, err := NewSQLOutboxBridge(opts...); err == nil {
			t.Fatal("invalid SQL option accepted")
		}
	}
	db, mock, err := sqlmock.New()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	mock.ExpectBegin()
	tx, err := db.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	mock.ExpectExec("INSERT INTO .*orders.*pg_current_xact_id").WithArgs("id", []byte("data"), []byte("{}")).WillReturnResult(sqlmock.NewResult(0, 1))
	pub, err := NewSQLOutboxBridge(WithSQLExecutor(tx))
	if err != nil {
		t.Fatal(err)
	}
	wm := message.NewMessageWithContext(t.Context(), "id", []byte("data"))
	if err = pub.Publish("orders", wm); err != nil {
		t.Fatal(err)
	}
	if err = pub.Close(); err != nil {
		t.Fatal(err)
	}
	mock.ExpectRollback()
	if err = tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err = mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// A subscription may be active before the host's Serve goroutine is scheduled.
func TestWatermillDrainBeforeServe(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	in := make(chan *message.Message, 1)
	in <- message.NewMessage("early", nil)
	ready := make(chan context.Context, 1)
	b, err := New(WithSubscriber(&subProbe{input: in, ready: ready}))
	if err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	sub := make(chan error, 1)
	go func() {
		sub <- b.Subscribe(ctx, "orders", func(c context.Context, _ spi.Message) error {
			close(started)
			select {
			case <-release:
				return c.Err()
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	pull := <-ready
	w := b.AsWorkerTransport()
	drain := make(chan error, 1)
	go func() { drain <- w.Drain(ctx) }()
	select {
	case err := <-drain:
		t.Fatalf("drain returned with an active subscriber before Serve: %v", err)
	case <-pull.Done():
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	close(release)
	for _, result := range []chan error{drain, sub} {
		select {
		case err := <-result:
			if err != nil {
				t.Fatal(err)
			}
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
	}
	if err := w.Serve(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.Subscribe(ctx, "orders", func(context.Context, spi.Message) error { return nil }); err == nil {
		t.Fatal("accepted new subscription after drain")
	}
}

func TestWatermillSubscribeLateCancelDoesNotSendToDLQ(t *testing.T) {
	p := new(pubProbe)
	wm := message.NewMessage("late", []byte("ok"))
	in := make(chan *message.Message, 1)
	in <- wm
	close(in)
	b, err := New(WithSubscriber(&subProbe{input: in}), WithDLQPublisher(p, "dead"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := b.Subscribe(ctx, "orders", func(context.Context, spi.Message) error {
		cancel()
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-wm.Acked():
	default:
		t.Fatal("succeeded message was not acked after late cancel")
	}
	if p.sent != nil {
		t.Fatalf("succeeded message sent to DLQ: %+v", p.sent)
	}
}

func TestWatermillRejectWithCanceledCtxNacksWithoutDLQ(t *testing.T) {
	p := new(pubProbe)
	wm := message.NewMessage("canceled", []byte("data"))
	b, err := New(WithPublisher(p), WithDLQPublisher(p, "dead"))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	d := &delivery{b: b, raw: wm, msg: FromWatermillMessage("orders", wm)}
	if err := d.reject(ctx, false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-wm.Nacked():
	default:
		t.Fatal("expected Nack on canceled non-terminal reject")
	}
	if p.sent != nil {
		t.Fatalf("non-terminal canceled message sent to DLQ: %+v", p.sent)
	}
}
