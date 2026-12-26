package prometheus

type Labels map[string]string

type Counter interface {
	Inc()
}

type CounterVec interface {
	WithLabelValues(lvs ...string) Counter
	MustCurryWith(labels Labels) CounterVec
	CurryWith(labels Labels) (CounterVec, error)
}

func WithLabelValues(lvs ...string) Counter                   { return nil }
func MustCurryWith(labels Labels) CounterVec                  { return nil }
func GetMetricWithLabelValues(lvs ...string) (Counter, error) { return nil, nil }
