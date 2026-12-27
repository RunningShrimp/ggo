package aiobs

import (
	"context"
	"strings"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"
)

const scope = "github.com/RunningShrimp/ggo/contrib/ai"

// CostEstimator returns a non-negative estimate in millionths of a US dollar.
// It must be safe for concurrent use and return promptly.
type CostEstimator func(model string, inputTokens, outputTokens int64) (usdMicros int64)

// Usage describes one logical operation. System and Model should be stable
// deployment identifiers. Never put customer data in these dimensions.
type Usage struct {
	System             string
	Model              string
	InputTokens        int64
	OutputTokens       int64
	TTFT               time.Duration
	Duration           time.Duration
	Retries429         int
	FinishReason       string
	Prompt, Completion string `json:"-"`
}

type config struct {
	mp       metric.MeterProvider
	tp       trace.TracerProvider
	estimate CostEstimator
	capture  bool
	retries  int
}

type Option func(*config) error

func WithMeterProvider(mp metric.MeterProvider) Option {
	return contract.CheckedOption(!contract.IsNil(mp), "aiobs: nil meter provider", func(c *config) { c.mp = mp })
}

func WithTracerProvider(tp trace.TracerProvider) Option {
	return contract.CheckedOption(!contract.IsNil(tp), "aiobs: nil tracer provider", func(c *config) { c.tp = tp })
}

func WithCostEstimator(fn CostEstimator) Option {
	return contract.CheckedOption(fn != nil, "aiobs: nil cost estimator", func(c *config) { c.estimate = fn })
}

// WithCapturePrompts permits explicitly provided text on spans only, up to
// 1024 bytes per field. Callers must remove sensitive content before opting in.
func WithCapturePrompts(on bool) Option {
	return func(c *config) error { c.capture = on; return nil }
}

// WithMaxRetries limits retries of HTTP 429 while opening a stream (default 2).
func WithMaxRetries(n int) Option {
	return contract.CheckedOption(n >= 0 && n <= 5, "aiobs: retries must be in [0,5]", func(c *config) { c.retries = n })
}

// Instrumentor is safe for concurrent use. It never reads global providers.
type Instrumentor struct {
	cfg            config
	tracer         trace.Tracer
	tokens         metric.Int64Histogram
	ttft, duration metric.Float64Histogram
	retries, cost  metric.Int64Counter
}

// NewInstrumentor uses a no-op implementation for each unconfigured signal.
func NewInstrumentor(opts ...Option) (*Instrumentor, error) {
	cfg := config{mp: metricnoop.NewMeterProvider(), tp: tracenoop.NewTracerProvider(), retries: 2}
	if err := contract.ApplyOptions(&cfg, opts, "aiobs: nil option"); err != nil {
		return nil, err
	}
	i := &Instrumentor{cfg: cfg, tracer: cfg.tp.Tracer(scope)}
	m := cfg.mp.Meter(scope)
	var err error
	if i.tokens, err = m.Int64Histogram("gen_ai.client.token.usage", metric.WithUnit("{token}")); err != nil {
		return nil, err
	}
	if i.ttft, err = m.Float64Histogram("gen_ai.client.time_to_first_token", metric.WithUnit("s")); err != nil {
		return nil, err
	}
	if i.duration, err = m.Float64Histogram("gen_ai.client.operation.duration", metric.WithUnit("s")); err != nil {
		return nil, err
	}
	if i.retries, err = m.Int64Counter("gen_ai.client.retries_429", metric.WithUnit("{retry}")); err != nil {
		return nil, err
	}
	if i.cost, err = m.Int64Counter("gen_ai.client.cost.usd_micros", metric.WithUnit("uUSD")); err != nil {
		return nil, err
	}
	return i, nil
}

// RecordUsage records one completed operation. Error details may contain
// provider request payloads, so only the outcome is exported.
func (i *Instrumentor) RecordUsage(ctx context.Context, u Usage, err error) {
	end := time.Now()
	ctx, s := i.tracer.Start(ctx, "gen_ai.client", trace.WithSpanKind(trace.SpanKindClient), trace.WithTimestamp(end.Add(-max(0, u.Duration))))
	defer s.End(trace.WithTimestamp(end))
	i.record(ctx, s, u, err)
}

func identifier(value string) string {
	if len(value) == 0 || len(value) > 128 {
		return "unknown"
	}
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("-_./:@", r)) {
			return "unknown"
		}
	}
	return value
}

func capture(value string) string {
	return strings.Clone(strings.ToValidUTF8(value[:min(len(value), 1024)], ""))
}

func (i *Instrumentor) record(ctx context.Context, s trace.Span, u Usage, err error) {
	system := attribute.String("gen_ai.system", identifier(u.System))
	model := attribute.String("gen_ai.request.model", identifier(u.Model))
	dims := metric.WithAttributes(system, model)
	in, out := max(0, u.InputTokens), max(0, u.OutputTokens)
	s.SetAttributes(system, model, attribute.Int64("gen_ai.usage.input_tokens", in), attribute.Int64("gen_ai.usage.output_tokens", out))
	if err != nil {
		s.SetStatus(codes.Error, "operation failed")
	}
	if u.FinishReason != "" {
		s.SetAttributes(attribute.StringSlice("gen_ai.response.finish_reasons", []string{identifier(u.FinishReason)}))
	}
	if i.cfg.capture && s.IsRecording() {
		if u.Prompt != "" {
			s.SetAttributes(attribute.String("gen_ai.prompt", capture(u.Prompt)))
		}
		if u.Completion != "" {
			s.SetAttributes(attribute.String("gen_ai.completion", capture(u.Completion)))
		}
	}
	i.tokens.Record(ctx, in, metric.WithAttributes(system, model, attribute.String("gen_ai.token.type", "input")))
	i.tokens.Record(ctx, out, metric.WithAttributes(system, model, attribute.String("gen_ai.token.type", "output")))
	if u.TTFT > 0 {
		i.ttft.Record(ctx, u.TTFT.Seconds(), dims)
	}
	if u.Duration > 0 {
		i.duration.Record(ctx, u.Duration.Seconds(), dims)
	}
	if u.Retries429 > 0 {
		i.retries.Add(ctx, int64(u.Retries429), dims)
	}
	if i.cfg.estimate != nil && (in > 0 || out > 0) {
		if cost := i.cfg.estimate(u.Model, in, out); cost >= 0 {
			i.cost.Add(ctx, cost, dims)
		}
	}
}
