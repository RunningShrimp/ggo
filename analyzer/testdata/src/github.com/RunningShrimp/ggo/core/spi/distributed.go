package spi

import "context"

type Message struct{}
type Publisher interface {
	Publish(context.Context, Message) error
}
type Subscriber interface {
	Subscribe(context.Context, string, func(context.Context, Message) error) error
}
