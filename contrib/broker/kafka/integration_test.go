//go:build integration

package kafkabroker

import (
	"context"
	"crypto/rand"
	"os"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kadm"
	"github.com/twmb/franz-go/pkg/kgo"
)

// Run with GGO_KAFKA_ADDR set to the advertised endpoint of an isolated
// rootless Podman Kafka broker with topic auto-creation enabled.
func TestKafkaIntegration(t *testing.T) {
	addr := os.Getenv("GGO_KAFKA_ADDR")
	if addr == "" {
		t.Fatal("GGO_KAFKA_ADDR is required")
	}
	topic := "ggo-orders-" + rand.Text()
	b := newBroker(t, WithName(topic), WithBrokers(addr), WithConsumerGroup(topic), WithClientOptions(kgo.AllowAutoTopicCreation()))
	if b.Client() == nil {
		t.Fatal("missing native client")
	}
	if err := b.Health(t.Context()); err != nil {
		t.Fatal(err)
	}
	admin := kadm.NewClient(b.Client())
	orderedAck(t, b, topic, func(want int64) {
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		offsets, err := admin.FetchOffsets(ctx, topic)
		if err != nil {
			t.Fatal(err)
		}
		var matched bool
		for _, o := range offsets[topic] {
			if o.Err != nil {
				t.Fatal(o.Err)
			}
			if o.At == want {
				matched = true
			}
		}
		if !matched {
			t.Fatalf("Kafka committed offsets: %+v, want %d", offsets, want)
		}
	})
}
