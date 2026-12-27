package telemetry

import (
	"context"
	"github.com/RunningShrimp/ggo/core/httpx"
	a "go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	"net/http"
)

func meter(ctx context.Context, r *http.Request, c metric.Counter, h metric.Histogram, id int, s string) {
	const kind = "orders"
	c.Add(ctx, 1, metric.WithAttributes(a.String("kind", kind), a.String("route", httpx.RoutePattern(ctx)), a.Int("code", 200)))
	c.Add(ctx, 1, metric.WithAttributes(a.String("path", r.URL.Path)))         // want "high-cardinality"
	h.Record(ctx, 1, metric.WithAttributes(a.String("uri", r.RequestURI)))     // want "high-cardinality"
	h.Record(ctx, 1, metric.WithAttributes(a.String("id", r.PathValue("id")))) // want "high-cardinality"
	c.Add(ctx, 1, metric.WithAttributes(a.Int("tenant", id)))                  // want "high-cardinality"
	c.Add(ctx, 1, metric.WithAttributes(a.Int64("user_id", 42)))               // want "high-cardinality"
	c.Add(ctx, 1, metric.WithAttributes(a.Float64("token", 1)))                // want "high-cardinality"
	_ = metric.WithAttributes(a.String("variant", s))                          // want "high-cardinality"
	_ = a.String("user_id", s)
	// ggo:allow GGO014 trusted finite cohort
	c.Add(ctx, 1, metric.WithAttributes(a.String("cohort", s)))
}
