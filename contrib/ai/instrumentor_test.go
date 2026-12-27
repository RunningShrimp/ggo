package aiobs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/RunningShrimp/ggo/contrib/ai"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

type observations struct {
	stream *aiobs.Instrumentor
	spans  *tracetest.SpanRecorder
	reader *sdkmetric.ManualReader
}

func observe(t *testing.T, opts ...aiobs.Option) observations {
	t.Helper()
	reader := sdkmetric.NewManualReader()
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := errors.Join(tp.Shutdown(ctx), mp.Shutdown(ctx)); err != nil {
			t.Error(err)
		}
	})
	i, err := aiobs.NewInstrumentor(append([]aiobs.Option{aiobs.WithMeterProvider(mp), aiobs.WithTracerProvider(tp)}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return observations{i, rec, reader}
}

func (o observations) metrics(t *testing.T) map[string]metricdata.Aggregation {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := o.reader.Collect(t.Context(), &rm); err != nil {
		t.Fatal(err)
	}
	out := make(map[string]metricdata.Aggregation)
	for _, scope := range rm.ScopeMetrics {
		for _, m := range scope.Metrics {
			out[m.Name] = m.Data
		}
	}
	return out
}
func attr(s sdktrace.ReadOnlySpan, k string) any {
	for _, a := range s.Attributes() {
		if a.Key == attribute.Key(k) {
			return a.Value.AsInterface()
		}
	}
	return nil
}

func TestAIInstrumentorOmitsPromptByDefault(t *testing.T) {
	o := observe(t)
	u := aiobs.Usage{System: "local", Model: "chat-1", InputTokens: 8, OutputTokens: 3, FinishReason: "stop", Prompt: "private-input", Completion: "private-output"}
	o.stream.RecordUsage(t.Context(), u, fmt.Errorf("provider %s %s", u.Prompt, u.Completion))
	spans := o.spans.Ended()
	if len(spans) != 1 || spans[0].Status().Code != codes.Error || attr(spans[0], "gen_ai.request.model") != u.Model {
		t.Fatal("missing usage span or error status")
	}
	for _, v := range []any{u, o.metrics(t), tracetest.SpanStubFromReadOnlySpan(spans[0])} {
		raw, err := json.Marshal(v)
		if err != nil || bytes.Contains(raw, []byte(u.Prompt)) || bytes.Contains(raw, []byte(u.Completion)) {
			t.Fatalf("private text retained in %T, marshal error %v", v, err)
		}
	}
	if attr(spans[0], "gen_ai.prompt") != nil || attr(spans[0], "gen_ai.completion") != nil {
		t.Fatal("default span contains raw content fields")
	}
}

func TestAIInstrumentorCaptureRequiresExplicitTextAndIsBounded(t *testing.T) {
	o := observe(t, aiobs.WithCapturePrompts(true))
	u := aiobs.Usage{Model: "chat", Prompt: "private-input", Completion: strings.Repeat("私", 5000)}
	o.stream.RecordUsage(t.Context(), u, errors.New(u.Prompt))
	s := o.spans.Ended()[0]
	content, ok := attr(s, "gen_ai.completion").(string)
	if !ok || !strings.HasPrefix(content, "私") || len(content) > 1024 || !utf8.ValidString(content) || attr(s, "gen_ai.prompt") != u.Prompt || strings.Contains(s.Status().Description, u.Prompt) {
		t.Fatal("unsafe capture")
	}
	raw, err := json.Marshal(o.metrics(t))
	if err != nil || bytes.Contains(raw, []byte(u.Prompt)) || bytes.Contains(raw, []byte("私")) {
		t.Fatal("prompt or completion in metrics")
	}
}

func TestAIInstrumentorUsageMetricsAndCost(t *testing.T) {
	calls := 0
	o := observe(t, aiobs.WithCostEstimator(func(model string, in, out int64) int64 {
		calls++
		if model != "chat-1" || in != 11 || out != 7 {
			t.Error("wrong price inputs")
		}
		return 123
	}))
	u := aiobs.Usage{System: "local", Model: "chat-1", InputTokens: 11, OutputTokens: 7, TTFT: 50 * time.Millisecond, Duration: 250 * time.Millisecond, Retries429: 2, FinishReason: "stop"}
	o.stream.RecordUsage(t.Context(), u, nil)
	metrics := o.metrics(t)
	tokens := metrics["gen_ai.client.token.usage"].(metricdata.Histogram[int64]).DataPoints
	if calls != 1 || len(tokens) != 2 {
		t.Fatalf("price calls %d, tokens %d", calls, len(tokens))
	}
	counts := map[string]int64{}
	for _, p := range tokens {
		key, _ := p.Attributes.Value("gen_ai.token.type")
		counts[key.AsString()] = p.Sum
		system, _ := p.Attributes.Value("gen_ai.system")
		model, _ := p.Attributes.Value("gen_ai.request.model")
		if p.Count != 1 || system.AsString() != "local" || model.AsString() != "chat-1" {
			t.Fatalf("missing dimensions %+v", p)
		}
	}
	if counts["input"] != 11 || counts["output"] != 7 {
		t.Fatalf("usage %v", counts)
	}
	for name, value := range map[string]float64{"gen_ai.client.operation.duration": .25, "gen_ai.client.time_to_first_token": .05} {
		points := metrics[name].(metricdata.Histogram[float64]).DataPoints
		if len(points) != 1 || points[0].Sum != value {
			t.Fatalf("bad %s timing %v", name, points)
		}
	}
	for name, value := range map[string]int64{"gen_ai.client.retries_429": 2, "gen_ai.client.cost.usd_micros": 123} {
		points := metrics[name].(metricdata.Sum[int64]).DataPoints
		if len(points) != 1 || points[0].Value != value {
			t.Fatalf("bad %s counter %v", name, points)
		}
	}
	s := o.spans.Ended()[0]
	if s.SpanKind() != trace.SpanKindClient || attr(s, "gen_ai.usage.input_tokens") != int64(11) || attr(s, "gen_ai.usage.output_tokens") != int64(7) || s.EndTime().Sub(s.StartTime()) != u.Duration {
		t.Fatal("incomplete usage span")
	}
}

func TestAIInstrumentorOptions(t *testing.T) {
	for _, opt := range []aiobs.Option{nil, aiobs.WithMaxRetries(-1), aiobs.WithMaxRetries(6), aiobs.WithCostEstimator(nil), aiobs.WithMeterProvider((*sdkmetric.MeterProvider)(nil)), aiobs.WithTracerProvider((*sdktrace.TracerProvider)(nil))} {
		if _, err := aiobs.NewInstrumentor(opt); err == nil {
			t.Error("invalid option accepted")
		}
	}
	for _, n := range []int{0, 5} {
		if _, err := aiobs.NewInstrumentor(aiobs.WithMaxRetries(n)); err != nil {
			t.Error(err)
		}
	}
}
