package semconv

import "go.opentelemetry.io/otel/attribute"

func ClientAddress(val string) attribute.KeyValue { return attribute.String("client.address", val) }
func UserID(val string) attribute.KeyValue        { return attribute.String("user.id", val) }
func ServiceName(val string) attribute.KeyValue   { return attribute.String("service.name", val) }
