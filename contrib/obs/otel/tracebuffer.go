package otelobs

import (
	"context"
	"math"
	"strings"
	"sync/atomic"
	"time"

	"github.com/RunningShrimp/ggo/kit/obs"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

type traceBufferProcessor struct {
	sink atomic.Pointer[obs.TraceBuffer]
}

// NewTraceBufferProcessor projects ended spans into a caller-owned buffer.
// Attach it with WithSpanProcessor only for local diagnostics. A nil buffer
// disables recording. No exporter, worker or global provider is installed.
func NewTraceBufferProcessor(buf *obs.TraceBuffer) sdktrace.SpanProcessor {
	p := new(traceBufferProcessor)
	p.sink.Store(buf)
	return p
}

func (*traceBufferProcessor) OnStart(context.Context, sdktrace.ReadWriteSpan) {}
func (*traceBufferProcessor) ForceFlush(context.Context) error                { return nil }
func (p *traceBufferProcessor) Shutdown(context.Context) error {
	p.sink.Store(nil)
	return nil
}

func (p *traceBufferProcessor) OnEnd(s sdktrace.ReadOnlySpan) {
	b := p.sink.Load()
	if b == nil || s == nil {
		return
	}
	sc, start, status := s.SpanContext(), s.StartTime(), s.Status()
	r := obs.SpanRecord{
		TraceID: sc.TraceID().String(), SpanID: sc.SpanID().String(),
		Name: s.Name(), Kind: s.SpanKind().String(), StartTime: start,
		DurationMs: float64(s.EndTime().Sub(start)) / float64(time.Millisecond),
		Error:      status.Code == codes.Error, StatusMsg: status.Description,
		Attributes: make(map[string]any),
	}
	if service, ok := s.Resource().Set().Value("service.name"); ok && service.Type() == attribute.STRING {
		r.Service = service.AsString()
	}
	if parent := s.Parent(); parent.IsValid() {
		r.ParentSpanID = parent.SpanID().String()
	}

	// Look for routing metadata beyond the 32 retained attributes, up to
	// the SDK's default span limit. Never expand arrays, events or links.
	attrs := s.Attributes()
	for _, a := range attrs[:min(len(attrs), 128)] {
		k, v := string(a.Key), a.Value
		switch v.Type() {
		case attribute.STRING:
			if k == "http.route" || k == "rpc.method" && r.Route == "" {
				r.Route = v.AsString()
			}
		case attribute.INT64:
			fallback := k == "http.status_code" || k == "rpc.grpc.status_code" || k == "rpc.response.status_code"
			if k == "http.response.status_code" || fallback && r.StatusCode == 0 {
				r.StatusCode = int(v.AsInt64())
			}
		}
		if len(r.Attributes) >= 32 || k == "" || len(k) > 512 || rawContent(strings.ToLower(k)) {
			continue
		}
		switch v.Type() {
		case attribute.BOOL, attribute.INT64, attribute.STRING:
			r.Attributes[k] = v.AsInterface()
		case attribute.FLOAT64:
			if f := v.AsFloat64(); !math.IsNaN(f) && !math.IsInf(f, 0) {
				r.Attributes[k] = f
			}
		}
	}
	b.Record(r)
}

// Omit raw payloads even when they contain no recognizable credential.
// TraceBuffer applies its standard and user-supplied redaction rules.
func rawContent(k string) bool {
	switch k {
	case "url.full", "url.query", "http.url", "http.target", "db.statement", "db.query.text":
		return true
	}
	return strings.Contains(k, ".header.") || strings.HasPrefix(k, "http.request.body") ||
		strings.HasPrefix(k, "http.response.body") || strings.HasPrefix(k, "gen_ai.prompt") ||
		strings.HasPrefix(k, "gen_ai.completion") || strings.HasPrefix(k, "gen_ai.input.messages") ||
		strings.HasPrefix(k, "gen_ai.output.messages")
}
