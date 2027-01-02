package natsbroker

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
)

func TestNATSIntegration(t *testing.T) {
	if os.Getenv("GGO_INTEGRATION") != "1" {
		t.Skip("set GGO_INTEGRATION=1 with GGO_NATS_URL to run real NATS integration test")
	}
	url := os.Getenv("GGO_NATS_URL")
	if url == "" {
		url = "nats://127.0.0.1:54222"
	}

	inbox, err := NewMemoryInbox(WithMaxEntries(100))
	if err != nil {
		t.Fatalf("NewMemoryInbox: %v", err)
	}
	dlqCount := atomic.Int32{}
	b, err := New(
		WithURL(url),
		WithInbox(inbox),
		WithDLQTopic("ggo.test.dlq"),
		WithOnPoison(func(context.Context, spi.Message, error) { dlqCount.Add(1) }),
	)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if _, err := b.Bind(ctx); err != nil {
		t.Fatalf("Bind: %v", err)
	}
	var got atomic.Int32
	var gotTrace atomic.Value
	subDone := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() {
			if r := recover(); r != nil {
				t.Errorf("subscribe panic: %v", r)
			}
		}()
		subDone <- b.Subscribe(ctx, "ggo.test.orders", func(_ context.Context, msg spi.Message) error {
			if msg.IdempotencyKey == "boom" {
				panic("real nats poison")
			}
			got.Add(1)
			gotTrace.Store(msg.Headers["traceparent"])
			return nil
		})
	})
	time.Sleep(100 * time.Millisecond)

	const tp = "00-0af7651916cd43dd8448eb211c80319c-b7ad6b7169203331-01"
	msg := spi.Message{
		Topic:          "ggo.test.orders",
		IdempotencyKey: "order-evt-1",
		Headers:        map[string]string{"traceparent": tp},
		Payload:        []byte(`{"order":"1"}`),
	}
	if err := b.Publish(ctx, msg); err != nil {
		t.Fatalf("Publish 1: %v", err)
	}
	if err := b.Publish(ctx, msg); err != nil {
		t.Fatalf("Publish dup: %v", err)
	}
	if err := b.Publish(ctx, spi.Message{Topic: "ggo.test.orders", IdempotencyKey: "boom", Payload: []byte("bad")}); err != nil {
		t.Fatalf("Publish poison: %v", err)
	}

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if got.Load() >= 1 && dlqCount.Load() >= 1 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	// Extra brief pause to make sure duplicate is NOT processed.
	time.Sleep(100 * time.Millisecond)

	if got.Load() != 1 {
		t.Fatalf("expected exactly 1 deduplicated message, got %d", got.Load())
	}
	if gotTrace.Load() != tp {
		t.Fatalf("expected traceparent %q, got %v", tp, gotTrace.Load())
	}
	if dlqCount.Load() != 1 {
		t.Fatalf("expected 1 poison message, got %d", dlqCount.Load())
	}

	cancel()
	<-subDone
	wg.Wait()
	if err := b.Drain(context.Background()); err != nil {
		t.Fatalf("Drain: %v", err)
	}
}

func integrationJetStream(t *testing.T, name string, subjects ...string) *Broker {
	t.Helper()
	if os.Getenv("GGO_INTEGRATION") != "1" {
		t.Skip("set GGO_INTEGRATION=1 with a JetStream-enabled NATS server")
	}
	url := os.Getenv("GGO_NATS_URL")
	if url == "" {
		url = "nats://127.0.0.1:54222"
	}
	opts := []Option{WithURL(url), WithJetStream(WithStream(name, subjects...))}
	if len(subjects) > 1 && strings.HasSuffix(subjects[1], ".dlq") {
		opts = append(opts, WithDLQTopic(subjects[1]))
	}
	b, err := New(opts...)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, err = b.Bind(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if js := b.JetStream(); js != nil {
			if err := js.DeleteStream(ctx, name); err != nil {
				t.Error(err)
			}
		}
		if err := b.Drain(ctx); err != nil {
			t.Error(err)
		}
	})
	if b.Conn() == nil || b.JetStream() == nil {
		t.Fatal("native handles unavailable")
	}
	return b
}

func TestNATSJetStreamDurableAckNackIntegration(t *testing.T) {
	stream := "ORDERS_" + rand.Text()
	topic := "ggo.orders." + stream
	b := integrationJetStream(t, stream, topic)
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	// Redeliver the first message, settle it, then resume billing on a new connection.
	// Only publish the next record after reconnecting so a prefetched, unacknowledged
	// record cannot depend on the server's default 30-second AckWait.
	for i, id := range []string{"first", "second"} {
		if err := b.Publish(ctx, spi.Message{Topic: topic, ID: id, TraceParent: "parent", Key: "k", Payload: []byte(id)}); err != nil {
			t.Fatal(err)
		}
		var attempts atomic.Int32
		subCtx, stop := context.WithCancel(ctx)
		err := b.SubscribeDelivery(subCtx, topic, func(ctx context.Context, d spi.Delivery) error {
			m := d.Message()
			if m.ID != id || string(m.Payload) != id || m.TraceParent != "parent" || m.Key != "k" {
				t.Errorf("bad message %+v", m)
			}
			if n := attempts.Add(1); i == 0 && n == 1 {
				return d.Nack(ctx, true)
			}
			if err := d.Ack(ctx); err != nil {
				return err
			}
			stop()
			return nil
		}, spi.WithConsumerGroup("billing"), spi.WithPrefetch(1))
		stop()
		if err != nil || ctx.Err() != nil || attempts.Load() != int32(2-i) {
			t.Fatalf("id=%q attempts=%d err=%v ctx=%v", id, attempts.Load(), err, ctx.Err())
		}
		if err = b.Drain(ctx); err != nil {
			t.Fatal(err)
		}
		if b.Conn() != nil || b.JetStream() != nil {
			t.Fatal("drained handles exposed")
		}
		b = integrationJetStream(t, stream, topic)
		c, err := b.JetStream().Consumer(ctx, stream, "billing")
		if err != nil {
			t.Fatal(err)
		}
		info, err := c.Info(ctx)
		if err != nil || info.NumAckPending != 0 || info.NumPending != 0 || info.AckFloor.Stream != uint64(i+1) {
			t.Fatalf("durable cursor: %+v %v", info, err)
		}
	}
}

func TestNATSJetStreamPoisonMessageTerminatedToDLQIntegration(t *testing.T) {
	stream := "POISON_" + rand.Text()
	topic := "ggo.poison." + stream
	b := integrationJetStream(t, stream, topic, topic+".dlq")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if err := b.Publish(ctx, spi.Message{Topic: topic, ID: "bad", Payload: []byte("poison")}); err != nil {
		t.Fatal(err)
	}
	if err := b.Publish(ctx, spi.Message{Topic: topic, ID: "good"}); err != nil {
		t.Fatal(err)
	}
	var attempts atomic.Int32
	subCtx, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	var wg sync.WaitGroup
	wg.Go(func() {
		defer func() {
			if v := recover(); v != nil {
				done <- fmt.Errorf("subscriber panic: %v", v)
			}
		}()
		done <- b.Subscribe(subCtx, topic, func(_ context.Context, m spi.Message) error {
			if m.ID == "bad" {
				attempts.Add(1)
				panic("bad message")
			}
			if m.ID != "good" {
				t.Errorf("unknown event: %s", m.ID)
			}
			return nil
		})
	})
	defer func() {
		stop()
		select {
		case err := <-done:
			if err != nil {
				t.Error(err)
			}
		case <-time.After(2 * time.Second):
			t.Error("subscriber did not stop")
		}
		wg.Wait()
	}()
	s, err := b.JetStream().Stream(ctx, stream)
	if err != nil {
		t.Fatal(err)
	}
	// Require server confirmation of both Term(poison) and automatic Ack(good).
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	settled := false
	for !settled {
		select {
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-tick.C:
			consumers := s.ListConsumers(ctx)
			for info := range consumers.Info() {
				settled = info.AckFloor.Stream == 2 && info.NumAckPending == 0 && info.NumPending == 0
			}
			if err := consumers.Err(); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Default maxDeliver=5 retries errors/panics until exhausted before DLQ + Term.
	if attempts.Load() != 5 {
		t.Fatalf("poison attempts=%d, want 5", attempts.Load())
	}
	dlq, err := s.GetLastMsgForSubject(ctx, topic+".dlq")
	if err != nil || string(dlq.Data) != "poison" || dlq.Header.Get("X-Original-Topic") != topic {
		t.Fatalf("missing DLQ message %+v %v", dlq, err)
	}
}
