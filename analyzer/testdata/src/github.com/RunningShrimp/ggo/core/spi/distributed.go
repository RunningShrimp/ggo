package spi

import "context"

type Message struct{}
type Delivery interface{ Message() Message }
type SubscribeOption func() error
type Publisher interface {
	Publish(context.Context, Message) error
}
type Subscriber interface {
	Subscribe(context.Context, string, func(context.Context, Message) error) error
}
type DeliverySubscriber interface {
	SubscribeDelivery(context.Context, string, func(context.Context, Delivery) error, ...SubscribeOption) error
}
