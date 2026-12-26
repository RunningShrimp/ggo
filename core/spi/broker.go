package spi

import "context"

// Message is the broker-agnostic envelope with raw payload and tracing headers.
type Message struct {
	Topic          string
	Key            string
	IdempotencyKey string
	Headers        map[string]string
	Payload        []byte
}

// Publisher sends messages to a topic or queue.
type Publisher interface {
	Publish(ctx context.Context, msg Message) error
}

// Subscriber consumes messages from a topic until ctx is canceled.
type Subscriber interface {
	Subscribe(ctx context.Context, topic string, fn func(ctx context.Context, msg Message) error) error
}
