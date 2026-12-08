// Package metrics exercises GGO007 alone: request-scoped values must not
// become metric labels.
package metrics

import (
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
)

func observe(r *http.Request, userID string) {
	prometheus.WithLabelValues(userID).Inc()       // want `high-cardinality metric label \(userID\)`
	prometheus.WithLabelValues(r.URL.Path).Inc()   // want `high-cardinality metric label \(r.URL.Path\)`
	prometheus.WithLabelValues(r.RequestURI).Inc() // want `high-cardinality metric label \(r.RequestURI\)`
	prometheus.WithLabelValues("orders_total").Inc()
}
