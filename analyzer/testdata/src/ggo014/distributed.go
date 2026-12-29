package telemetry

import (
	"context"
	"github.com/RunningShrimp/ggo/core/httpx"
	a "go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
	"net/http"
)

func meter(ctx context.Context, r *http.Request, c metric.Counter, h metric.Histogram, id int, s string, ok bool) {
	const kind = "orders"
	const userKey a.Key = "user.id"
	outcome := "ok"
	if !ok {
		outcome = "fail"
	}
	route := httpx.RoutePattern(ctx)
	c.Add(ctx, 1, metric.WithAttributes(a.String("kind", kind), a.String("outcome", outcome), a.String("route", route), a.Int("code", 200), semconv.ServiceName("orders")))
	c.Add(ctx, 1, metric.WithAttributes(a.String("path", r.URL.Path)))                           // want "high-cardinality"
	h.Record(ctx, 1, metric.WithAttributes(a.String("uri", r.RequestURI)))                       // want "high-cardinality"
	h.Record(ctx, 1, metric.WithAttributes(a.String("id", r.PathValue("id"))))                   // want "high-cardinality"
	c.Add(ctx, 1, metric.WithAttributes(a.Int("tenant", id)))                                    // want "high-cardinality"
	c.Add(ctx, 1, metric.WithAttributes(a.Int64("user_id", 42)))                                 // want "high-cardinality"
	c.Add(ctx, 1, metric.WithAttributes(a.Float64("token", 1)))                                  // want "high-cardinality"
	c.Add(ctx, 1, metric.WithAttributes(a.Key("user.id").String("x")))                           // want "high-cardinality"
	c.Add(ctx, 1, metric.WithAttributes(userKey.String("x")))                                    // want "high-cardinality"
	c.Add(ctx, 1, metric.WithAttributes(semconv.ClientAddress("1.2.3.4")))                       // want "high-cardinality"
	c.Add(ctx, 1, metric.WithAttributes(semconv.UserID("u1")))                                   // want "high-cardinality"
	c.Add(ctx, 1, metric.WithAttributes(a.KeyValue{Key: "order_id", Value: a.StringValue("1")})) // want "high-cardinality"
	kv := a.String("trace_id", "abc")                                                            // want "high-cardinality"
	c.Add(ctx, 1, metric.WithAttributes(kv))
	set := a.NewSet(a.String("email", "a@b")) // want "high-cardinality"
	c.Add(ctx, 1, metric.WithAttributeSet(set))
	_ = metric.WithAttributeSet(a.NewSet(a.String("client.address", "x"))) // want "high-cardinality"
	_ = metric.WithAttributes(a.String("enduser.id", "x"))                 // want "high-cardinality"
	_ = metric.WithAttributes(a.String("session.id", "x"))                 // want "high-cardinality"
	_ = metric.WithAttributes(a.String("url.full", "x"))                   // want "high-cardinality"
	_ = metric.WithAttributes(a.String("variant", s))                      // want "high-cardinality"
	_ = a.String("user_id", s)
	// ggo:allow GGO014 trusted finite cohort
	c.Add(ctx, 1, metric.WithAttributes(a.String("cohort", s)))
}
