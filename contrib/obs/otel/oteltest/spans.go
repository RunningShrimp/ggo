// Package oteltest adapts completed SDK spans to the SDK-free testkit view.
package oteltest

import (
	"github.com/RunningShrimp/ggo/testkit"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// RecordedSpans snapshots ended spans in completion order.
func RecordedSpans(rec *tracetest.SpanRecorder) []testkit.RecordedSpan {
	ended := rec.Ended()
	out := make([]testkit.RecordedSpan, 0, len(ended))
	for _, s := range ended {
		sc := s.SpanContext()
		span := testkit.RecordedSpan{
			Name:       s.Name(),
			TraceID:    sc.TraceID().String(),
			SpanID:     sc.SpanID().String(),
			Attributes: map[string]string{},
			Error:      s.Status().Code == codes.Error,
		}
		if parent := s.Parent(); parent.IsValid() {
			span.ParentID = parent.SpanID().String()
		}
		for _, attr := range s.Attributes() {
			span.Attributes[string(attr.Key)] = attr.Value.String()
		}
		out = append(out, span)
	}
	return out
}
