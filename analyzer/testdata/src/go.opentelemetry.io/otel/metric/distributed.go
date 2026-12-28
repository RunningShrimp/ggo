package metric

import (
	"context"
	"go.opentelemetry.io/otel/attribute"
)

type Counter interface {
	Add(context.Context, int64, ...Option)
}
type Histogram interface {
	Record(context.Context, int64, ...Option)
}
type Option struct{}

func WithAttributes(...attribute.KeyValue) Option { return Option{} }
func WithAttributeSet(attribute.Set) Option       { return Option{} }
