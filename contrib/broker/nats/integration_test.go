package natsbroker

import (
	"context"
	"os"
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
	go func() {
		subDone <- b.Subscribe(ctx, "ggo.test.orders", func(_ context.Context, msg spi.Message) error {
			if msg.IdempotencyKey == "boom" {
				panic("real nats poison")
			}
			got.Add(1)
			gotTrace.Store(msg.Headers["traceparent"])
			return nil
		})
	}()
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
	if err := b.Drain(context.Background()); err != nil {
		t.Fatalf("Drain: %v", err)
	}
}
