// Package prometheus is the analysistest stub of the metrics client so
// GGO007 fixtures type-check.
package prometheus

// Counter is a minimal counter interface.
type Counter interface {
	Inc()
}

// WithLabelValues is the label-writing constructor GGO007 inspects.
func WithLabelValues(lvs ...string) Counter { return nil }
