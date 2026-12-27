package oteltest_test

import (
	"testing"

	"github.com/RunningShrimp/ggo/contrib/obs/otel/oteltest"
	"github.com/RunningShrimp/ggo/testkit"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestDistributedTestkit_SpanRecorder(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	tp := trace.NewTracerProvider(trace.WithSpanProcessor(rec))
	defer tp.Shutdown(t.Context())
	tr := tp.Tracer("test")
	ctx, p := tr.Start(t.Context(), "parent")
	_, c := tr.Start(ctx, "child")
	c.SetStatus(codes.Error, "failed")
	c.SetAttributes(attribute.Int("attempt", 2))
	c.End()
	p.End()
	spans := oteltest.RecordedSpans(rec)
	if len(spans) != 2 {
		t.Fatal(spans)
	}
	parent, child := testkit.AssertSpanExists(t, spans, "parent"), testkit.AssertSpanExists(t, spans, "child")
	testkit.AssertSpanTracePropagation(t, parent, child)
	if parent.Error || parent.ParentID != "" || !child.Error || child.Attributes["attempt"] != "2" || child.SpanID == parent.SpanID || child.TraceID != c.SpanContext().TraceID().String() {
		t.Fatal(spans)
	}
}
