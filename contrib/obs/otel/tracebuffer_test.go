package otelobs_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	otelobs "github.com/RunningShrimp/ggo/contrib/obs/otel"
	"github.com/RunningShrimp/ggo/kit/obs"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

func traceBuffer(t *testing.T, opts ...obs.TraceBufferOption) *obs.TraceBuffer {
	t.Helper()
	b, err := obs.NewTraceBuffer(opts...)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestTraceBufferProcessor_ProjectsEndedSpans(t *testing.T) {
	b := traceBuffer(t)
	p, err := otelobs.NewProvider(t.Context(), otelobs.WithServiceName("order-svc"), otelobs.WithSpanProcessor(otelobs.NewTraceBufferProcessor(b)))
	if err != nil {
		t.Fatal(err)
	}
	defer p.OnStop(t.Context())
	tr := p.TracerProvider().Tracer("receipts")
	ctx, root := tr.Start(t.Context(), "root")
	start := time.Date(2026, 1, 1, 2, 3, 4, 0, time.UTC)
	_, span := tr.Start(ctx, "GET /orders/{id}", trace.WithSpanKind(trace.SpanKindServer), trace.WithTimestamp(start))
	span.SetAttributes(attribute.String("http.route", "/orders/{id}"), attribute.Int("http.response.status_code", 503), attribute.Bool("retry", true), attribute.Float64("ratio", 0.25))
	span.SetStatus(codes.Error, "unavailable")
	if b.Query(obs.TraceQuery{}).Total != 0 {
		t.Fatal("recorded in-flight span")
	}
	span.End(trace.WithTimestamp(start.Add(3654 * time.Microsecond)))
	root.End()
	sc := span.SpanContext()
	q := obs.TraceQuery{TraceID: sc.TraceID().String(), Route: "/orders/{id}", StatusGTE: 500, MinLatencyMs: 3.5}
	result := b.Query(q)
	if result.Total != 1 || len(result.Spans) != 1 {
		t.Fatalf("filtered result %+v", result)
	}
	r := result.Spans[0]
	if r.SpanID != sc.SpanID().String() || r.ParentSpanID != root.SpanContext().SpanID().String() || r.Service != "order-svc" || r.Kind != "server" || r.Name != "GET /orders/{id}" || !r.StartTime.Equal(start) || r.DurationMs != 3.654 || !r.Error || r.StatusCode != 503 || r.StatusMsg != "unavailable" {
		t.Fatalf("projection %+v", r)
	}
	if r.Attributes["retry"] != true || r.Attributes["ratio"] != 0.25 || r.Attributes["http.response.status_code"] != float64(503) {
		t.Fatalf("lost scalar types: %+v", r.Attributes)
	}
	all := b.Query(obs.TraceQuery{})
	if all.Total != 2 || all.Spans[0].Name != "root" || all.Spans[0].ParentSpanID != "" || all.Spans[0].Error {
		t.Fatalf("root %+v", all)
	}
}

func TestTraceBufferProcessor_RedactsSecretsAndSkipsComplexAttributes(t *testing.T) {
	b := traceBuffer(t, obs.WithTraceBufferSensitiveKeys("customer.email"))
	proc := otelobs.NewTraceBufferProcessor(b)
	const marker = "should-never-survive"
	big := strings.Repeat(marker, 1<<16)
	s := tracetest.SpanStub{
		Name:     "Bearer " + marker,
		Resource: resource.NewSchemaless(attribute.String("service.name", "secret="+marker), attribute.String("host.name", marker)),
		Status:   sdktrace.Status{Code: codes.Error, Description: "Bearer " + marker},
		Attributes: []attribute.KeyValue{
			attribute.String("http.route", "Cookie: "+marker),
			attribute.String("Authorization", marker),
			attribute.String("customer.email", marker),
			attribute.String("note", "Bearer "+marker),
			attribute.String("large", big),
			attribute.String(big, marker),
			attribute.StringSlice("many", []string{big, marker}),
			attribute.ByteSlice("raw", []byte(marker)),
			attribute.Slice("nested", attribute.StringValue(marker)),
			attribute.Map("object", attribute.String("data", marker)),
			attribute.Float64("nan", math.NaN()),
			attribute.Float64("inf", math.Inf(1)),
			attribute.String("url.full", "https://example.test/?value="+marker),
			attribute.String("http.request.header.x-identity", marker),
			attribute.String("db.statement", marker),
			attribute.String("gen_ai.prompt", marker),
			attribute.String("order.region", "east"),
		},
		Events: []sdktrace.Event{{Name: marker}},
	}
	proc.OnEnd(s.Snapshot())
	q := b.Query(obs.TraceQuery{})
	raw, err := json.Marshal(q)
	if err != nil || q.Total != 1 || q.Dropped != 0 || bytes.Contains(raw, []byte(marker)) || len(raw) > 4096 {
		t.Fatalf("unsafe record: total=%d dropped=%d bytes=%d err=%v", q.Total, q.Dropped, len(raw), err)
	}
	r := q.Spans[0]
	if r.Name != "[REDACTED]" || r.Service != "[REDACTED]" || r.Route != "[REDACTED]" || r.StatusMsg != "[REDACTED]" || r.Attributes["order.region"] != "east" {
		t.Fatal("wrong metadata redaction or lost safe attribute")
	}
	for _, k := range []string{"Authorization", "customer.email", "note", "large"} {
		if r.Attributes[k] != "[REDACTED]" {
			t.Errorf("not redacted %s", k)
		}
	}
	for _, k := range []string{"many", "raw", "nested", "object", "nan", "inf", "url.full", "http.request.header.x-identity", "db.statement", "gen_ai.prompt"} {
		if _, ok := r.Attributes[k]; ok {
			t.Errorf("copied disallowed attribute %s", k)
		}
	}
}

func TestTraceBufferProcessor_LateRouteAndRPC(t *testing.T) {
	b := traceBuffer(t)
	proc := otelobs.NewTraceBufferProcessor(b)
	attrs := make([]attribute.KeyValue, 64)
	for i := range attrs {
		attrs[i] = attribute.Int(fmt.Sprintf("attr_%d", i), i)
	}
	attrs = append(attrs, attribute.String("http.route", "/late"), attribute.Int("http.response.status_code", 201))
	proc.OnEnd(tracetest.SpanStub{Name: "op", Attributes: attrs}.Snapshot())
	result := b.Query(obs.TraceQuery{Route: "/late", StatusGTE: 201})
	if result.Total != 1 || len(result.Spans[0].Attributes) != 32 {
		t.Fatalf("overflow %+v", result)
	}
	proc.OnEnd(tracetest.SpanStub{Name: "rpc", Attributes: []attribute.KeyValue{attribute.String("rpc.method", "Inventory/Reserve"), attribute.Int("rpc.grpc.status_code", 14)}}.Snapshot())
	rpc := b.Query(obs.TraceQuery{Route: "Inventory/Reserve"})
	if rpc.Total != 1 || rpc.Spans[0].StatusCode != 14 {
		t.Fatalf("rpc %+v", rpc)
	}
}

func TestTraceBufferProcessor_ConcurrentOnEndAndShutdown(t *testing.T) {
	b := traceBuffer(t, obs.WithTraceBufferMaxSpans(8))
	proc := otelobs.NewTraceBufferProcessor(b)
	s := tracetest.SpanStub{Name: "shared", Attributes: []attribute.KeyValue{attribute.Int("attempt", 1)}}.Snapshot()
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 64 {
				proc.OnEnd(s)
				if b.Query(obs.TraceQuery{Limit: 1}).Total > 8 {
					t.Error("unbounded records")
				}
			}
		})
	}
	wg.Wait()
	if err := proc.ForceFlush(t.Context()); err != nil {
		t.Fatal(err)
	}
	if q := b.Query(obs.TraceQuery{}); q.Total != 8 || q.Dropped != 504 {
		t.Fatalf("inconsistent counts %+v", q)
	}
	for range 4 {
		wg.Go(func() {
			if err := proc.Shutdown(t.Context()); err != nil {
				t.Error(err)
			}
			proc.OnEnd(s)
		})
	}
	wg.Wait()
	if b.Query(obs.TraceQuery{}).Dropped != 504 {
		t.Fatal("accepted a span after shutdown")
	}
	noop := otelobs.NewTraceBufferProcessor(nil)
	noop.OnStart(t.Context(), nil)
	noop.OnEnd(s)
	if n := testing.AllocsPerRun(100, func() { noop.OnEnd(s) }); n != 0 {
		t.Fatalf("disabled processor allocated %v times", n)
	}
}

func TestTraceBufferProcessor_RejectsBinaryRoutingFields(t *testing.T) {
	b := traceBuffer(t)
	p := otelobs.NewTraceBufferProcessor(b)
	for _, k := range []string{"http.route", "rpc.method"} {
		// ByteSlice shares the SDK's internal string representation with
		// attribute.String. AsString alone doesn't enforce the type.
		p.OnEnd(tracetest.SpanStub{
			Resource:   resource.NewSchemaless(attribute.ByteSlice("service.name", []byte("binary identity"))),
			Attributes: []attribute.KeyValue{attribute.ByteSlice(k, []byte("private payload"))},
		}.Snapshot())
	}
	q := b.Query(obs.TraceQuery{})
	if q.Total != 2 {
		t.Fatalf("lost spans: %d", q.Total)
	}
	for _, s := range q.Spans {
		if s.Route != "" || s.Service != "" || len(s.Attributes) != 0 {
			t.Error("projected binary attribute as routing metadata")
		}
	}
}

func TestTraceBufferProcessor_SensitiveProjection(t *testing.T) {
	for _, key := range []string{"http.route", "rpc.method"} {
		b := traceBuffer(t, obs.WithTraceBufferSensitiveKeys(key, "SERVICE.NAME", "span.name"))
		p := otelobs.NewTraceBufferProcessor(b)
		p.OnEnd(tracetest.SpanStub{Name: "sensitive name", Resource: resource.NewSchemaless(attribute.String("service.name", "sensitive service")), Attributes: []attribute.KeyValue{attribute.String(key, "sensitive route")}}.Snapshot())
		q := b.Query(obs.TraceQuery{})
		raw, err := json.Marshal(q)
		if err != nil || q.Total != 1 || bytes.Contains(raw, []byte("sensitive")) {
			t.Errorf("custom redaction lost projecting %s", key)
		}
	}
}
