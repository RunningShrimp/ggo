package metrics

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"unicode/utf8"

	"github.com/RunningShrimp/ggo/contrib/obs/prom"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/prometheus/client_golang/prometheus"
	"go.opentelemetry.io/otel/attribute"
)

type reqWrapper struct{ req *http.Request }
type createReq struct{ UserID string }

func (w reqWrapper) Request() *http.Request { return w.req }

func normalizeMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodPost:
		return method
	default:
		return "OTHER"
	}
}

func normalizeStatus(code int) string {
	if code < 100 || code > 599 {
		return "0"
	}
	return strconv.Itoa(code)
}

func normalizeMethodNested(method string) string {
	switch method {
	case http.MethodGet:
		return method
	default:
		if method != "" {
			return method
		}
		return "OTHER"
	}
}

func dynamicCall() string { return "x" }

var constLabels = map[int]string{1: "one", 2: "two"}

type anyHolder struct{ Label string }

func unrelatedSwitchHidesUnsafeReturn(method string, flag int) string {
	switch flag {
	case 1:
		return "ok"
	}
	return method
}

func observe(ctx context.Context, r *http.Request, req *http.Request, c reqWrapper, dtoReq createReq, h anyHolder, dynMap map[string]string, userID string, dynamic string, id int, failed bool, ids []string) {
	const staticLabel = "orders_total"
	status := "ok"
	if failed {
		status = "err"
	}
	prometheus.WithLabelValues(status).Inc()
	prometheus.WithLabelValues(userID).Inc()                    // want `high-cardinality metric label \(userID\)`
	prometheus.WithLabelValues(dynamic).Inc()                   // want `high-cardinality metric label \(dynamic\)`
	prometheus.WithLabelValues(r.URL.Path).Inc()                // want `high-cardinality metric label \(r.URL.Path\)`
	prometheus.WithLabelValues(req.URL.Path).Inc()              // want `high-cardinality metric label \(req.URL.Path\)`
	prometheus.WithLabelValues(c.Request().URL.Path).Inc()      // want `high-cardinality metric label \(c.Request\(\).URL.Path\)`
	prometheus.WithLabelValues(r.RequestURI).Inc()              // want `high-cardinality metric label \(r.RequestURI\)`
	prometheus.WithLabelValues(r.PathValue("id")).Inc()         // want `high-cardinality metric label \(r.PathValue\)`
	prometheus.WithLabelValues(r.Method).Inc()                  // want `high-cardinality metric label \(r.Method\)`
	prometheus.WithLabelValues(dtoReq.UserID).Inc()             // want `high-cardinality metric label`
	prometheus.WithLabelValues(strconv.Itoa(id)).Inc()          // want `high-cardinality metric label`
	prometheus.WithLabelValues(fmt.Sprintf("u:%d", id)).Inc()   // want `high-cardinality metric label`
	prometheus.WithLabelValues(r.Header.Get("X-User")).Inc()    // want `high-cardinality metric label`
	prometheus.WithLabelValues("u:" + userID).Inc()             // want `high-cardinality metric label`
	prometheus.MustCurryWith(prometheus.Labels{"user": userID}) // want `high-cardinality metric label \(userID\)`
	prometheus.With(prometheus.Labels{"user": userID}).Inc()    // want `high-cardinality metric label \(userID\)`
	route := httpx.RoutePattern(ctx)
	nm := normalizeMethod(r.Method)
	ns := normalizeStatus(id)
	prometheus.WithLabelValues(route, nm, ns).Inc()
	prometheus.WithLabelValues(normalizeMethodNested(r.Method)).Inc()                // want `high-cardinality metric label`
	prometheus.WithLabelValues(unrelatedSwitchHidesUnsafeReturn(r.Method, id)).Inc() // want `high-cardinality metric label`
	prometheus.WithLabelValues(constLabels[id]).Inc()
	prometheus.WithLabelValues(dynMap[userID]).Inc() // want `high-cardinality metric label`
	prometheus.WithLabelValues(dynamicCall()).Inc()  // want `high-cardinality metric label`
	prometheus.WithLabelValues(h.Label).Inc()        // want `high-cardinality metric label`
	ranged := "ok"
	for _, ranged = range ids {
		prometheus.WithLabelValues(ranged).Inc() // want `high-cardinality metric label \(ranged\)`
	}
	prometheus.WithLabelValues("orders_total").Inc()
	prometheus.WithLabelValues(staticLabel).Inc()
	prom.WithLabelValues(userID) // want `high-cardinality metric label \(userID\)`
	// OTel Trace attributes are NOT metric labels — must not false-positive.
	_ = attribute.String("user.id", userID)
	m := &routeMetrics{known: make(map[string]struct{}), other: make(map[string]struct{}), max: 16}
	nr := m.boundRoute(dynamic)
	nrRev := m.boundRouteReversed(dynamic)
	nrNoCap := m.noCapRoute(dynamic)
	nrInv := m.invertedCapRoute(dynamic)
	nrRetOv := m.overflowReturnsParam(dynamic)
	nrDel := m.deleteRoute(dynamic)
	nrClr := m.clearRoute(dynamic)
	nrDiff := m.diffMapInsert(dynamic)
	nrElse := m.elseBypass(dynamic)
	nrDiffLkp := m.diffMapLookup(dynamic)
	nrPreIns := m.insertBeforeCap(dynamic)
	nrLocal := localMapCap(dynamic)
	nrCapSelf := m.capMentionsSelf(dynamic)
	nrReassign := m.reassignMap(dynamic)
	nrMutKey := m.insertOtherKey(dynamic)
	nrNoIns := m.missingInsert(dynamic)
	nrGoto := m.gotoBypass(dynamic)
	prometheus.WithLabelValues(nr).Inc()         // want `high-cardinality metric label \(nr\)`
	prometheus.WithLabelValues(nrRev).Inc()      // want `high-cardinality metric label \(nrRev\)`
	prometheus.WithLabelValues(nrNoCap).Inc()    // want `high-cardinality metric label \(nrNoCap\)`
	prometheus.WithLabelValues(nrInv).Inc()      // want `high-cardinality metric label \(nrInv\)`
	prometheus.WithLabelValues(nrRetOv).Inc()    // want `high-cardinality metric label \(nrRetOv\)`
	prometheus.WithLabelValues(nrDel).Inc()      // want `high-cardinality metric label \(nrDel\)`
	prometheus.WithLabelValues(nrClr).Inc()      // want `high-cardinality metric label \(nrClr\)`
	prometheus.WithLabelValues(nrDiff).Inc()     // want `high-cardinality metric label \(nrDiff\)`
	prometheus.WithLabelValues(nrElse).Inc()     // want `high-cardinality metric label \(nrElse\)`
	prometheus.WithLabelValues(nrDiffLkp).Inc()  // want `high-cardinality metric label \(nrDiffLkp\)`
	prometheus.WithLabelValues(nrPreIns).Inc()   // want `high-cardinality metric label \(nrPreIns\)`
	prometheus.WithLabelValues(nrLocal).Inc()    // want `high-cardinality metric label \(nrLocal\)`
	prometheus.WithLabelValues(nrCapSelf).Inc()  // want `high-cardinality metric label \(nrCapSelf\)`
	prometheus.WithLabelValues(nrReassign).Inc() // want `high-cardinality metric label \(nrReassign\)`
	prometheus.WithLabelValues(nrMutKey).Inc()   // want `high-cardinality metric label \(nrMutKey\)`
	prometheus.WithLabelValues(nrNoIns).Inc()    // want `high-cardinality metric label \(nrNoIns\)`
	prometheus.WithLabelValues(nrGoto).Inc()     // want `high-cardinality metric label \(nrGoto\)`
}

const (
	unmatchedRoute = "UNMATCHED"
	overflowRoute  = "OVERFLOW"
)

type routeMetrics struct {
	mu    sync.Mutex
	known map[string]struct{}
	other map[string]struct{}
	max   int
}

func (m *routeMetrics) boundRoute(route string) string {
	if route == "" || !utf8.ValidString(route) {
		return unmatchedRoute
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.known[route]; ok {
		return route
	}
	if len(m.known) >= m.max {
		return overflowRoute
	}
	m.known[route] = struct{}{}
	return route
}

func (m *routeMetrics) boundRouteReversed(route string) string {
	if _, ok := m.known[route]; ok {
		return route
	}
	if m.max <= len(m.known) {
		return overflowRoute
	}
	m.known[route] = struct{}{}
	return route
}

func (m *routeMetrics) noCapRoute(route string) string {
	if _, ok := m.known[route]; ok {
		return route
	}
	m.known[route] = struct{}{}
	return route
}

func (m *routeMetrics) invertedCapRoute(route string) string {
	if len(m.known) < m.max {
		return overflowRoute
	}
	m.known[route] = struct{}{}
	return route
}

func (m *routeMetrics) overflowReturnsParam(route string) string {
	if len(m.known) >= m.max {
		return route
	}
	m.known[route] = struct{}{}
	return route
}

func (m *routeMetrics) deleteRoute(route string) string {
	if len(m.known) >= m.max {
		return overflowRoute
	}
	delete(m.known, route)
	m.known[route] = struct{}{}
	return route
}

func (m *routeMetrics) clearRoute(route string) string {
	if len(m.known) >= m.max {
		return overflowRoute
	}
	clear(m.known)
	m.known[route] = struct{}{}
	return route
}

func (m *routeMetrics) diffMapInsert(route string) string {
	if len(m.known) >= m.max {
		return overflowRoute
	}
	m.other[route] = struct{}{}
	return route
}

func (m *routeMetrics) elseBypass(route string) string {
	if len(m.known) >= m.max {
		return overflowRoute
	} else {
		return route
	}
}

func (m *routeMetrics) diffMapLookup(route string) string {
	if _, ok := m.other[route]; ok {
		return route
	}
	if len(m.known) >= m.max {
		return overflowRoute
	}
	m.known[route] = struct{}{}
	return route
}

func (m *routeMetrics) insertBeforeCap(route string) string {
	m.known[route] = struct{}{}
	if len(m.known) >= m.max {
		return overflowRoute
	}
	return route
}

func localMapCap(route string) string {
	seen := make(map[string]struct{})
	if len(seen) >= 16 {
		return overflowRoute
	}
	seen[route] = struct{}{}
	return route
}

func (m *routeMetrics) capMentionsSelf(route string) string {
	if len(m.known) > len(m.known) {
		return overflowRoute
	}
	m.known[route] = struct{}{}
	return route
}

func (m *routeMetrics) reassignMap(route string) string {
	if len(m.known) >= m.max {
		return overflowRoute
	}
	m.known = make(map[string]struct{})
	m.known[route] = struct{}{}
	return route
}

func (m *routeMetrics) insertOtherKey(route string) string {
	if len(m.known) >= m.max {
		return overflowRoute
	}
	m.known["other"] = struct{}{}
	m.known[route] = struct{}{}
	return route
}

func (m *routeMetrics) missingInsert(route string) string {
	if len(m.known) >= m.max {
		return overflowRoute
	}
	return route
}

func (m *routeMetrics) gotoBypass(route string) string {
	if route != "" {
		goto skip
	}
	if len(m.known) >= m.max {
		return overflowRoute
	}
skip:
	m.known[route] = struct{}{}
	return route
}
