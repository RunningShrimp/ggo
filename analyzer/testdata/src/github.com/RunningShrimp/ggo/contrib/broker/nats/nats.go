package natsbroker

import (
	"context"

	"github.com/RunningShrimp/ggo/core/spi"
)

type Option struct{}
type Broker struct{}

func New(...Option) (*Broker, error)      { return nil, nil }
func WithInvokerMiddleware(...any) Option { return Option{} }
func (*Broker) Subscribe(context.Context, string, func(context.Context, spi.Message) error) error {
	return nil
}
func (*Broker) SubscribeDelivery(
	context.Context, string, func(context.Context, spi.Delivery) error, ...spi.SubscribeOption,
) error {
	return nil
}
