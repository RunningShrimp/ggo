package metrics

import (
	"net/http"

	"github.com/RunningShrimp/ggo/contrib/obs/prom"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"
)

type reqWrapper struct{ req *http.Request }

func (w reqWrapper) Request() *http.Request { return w.req }

func observe(r *http.Request, req *http.Request, c reqWrapper, userID string, dynamic string) {
	const staticLabel = "orders_total"
	prometheus.WithLabelValues(userID).Inc()                    // want `high-cardinality metric label \(userID\)`
	prometheus.WithLabelValues(dynamic).Inc()                   // want `high-cardinality metric label \(dynamic\)`
	prometheus.WithLabelValues(r.URL.Path).Inc()                // want `high-cardinality metric label \(r.URL.Path\)`
	prometheus.WithLabelValues(req.URL.Path).Inc()              // want `high-cardinality metric label \(req.URL.Path\)`
	prometheus.WithLabelValues(c.Request().URL.Path).Inc()      // want `high-cardinality metric label \(c.Request\(\).URL.Path\)`
	prometheus.WithLabelValues(r.RequestURI).Inc()              // want `high-cardinality metric label \(r.RequestURI\)`
	prometheus.WithLabelValues(r.PathValue("id")).Inc()         // want `high-cardinality metric label \(r.PathValue\)`
	prometheus.WithLabelValues(r.Method).Inc()                  // want `high-cardinality metric label \(r.Method\)`
	prometheus.MustCurryWith(prometheus.Labels{"user": userID}) // want `high-cardinality metric label \(userID\)`
	prometheus.WithLabelValues("orders_total").Inc()
	prometheus.WithLabelValues(staticLabel).Inc()
	prom.WithLabelValues(userID) // want `high-cardinality metric label \(userID\)`
	// OTel Trace attributes are NOT metric labels — must not false-positive.
	_ = attribute.String("user.id", userID)
}
