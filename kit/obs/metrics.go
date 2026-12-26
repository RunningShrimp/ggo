package obs

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
)

// Registry 是低基数指标注册表，渲染 Prometheus 文本格式（docs/design/02
// §2.2：绝不将 URL Path/UserID/OrderID 写入 Label）。
type Registry struct {
	mu       sync.Mutex
	counters map[string]*Counter
	gauges   map[string]*Gauge
	histos   map[string]*Histogram
}

// NewRegistry 构造空注册表。
func NewRegistry() *Registry {
	return &Registry{
		counters: make(map[string]*Counter),
		gauges:   make(map[string]*Gauge),
		histos:   make(map[string]*Histogram),
	}
}

// Counter 是单调递增计数器（labels 为注册期声明的标签名，Inc 传同序值）。
type Counter struct {
	name   string
	help   string
	labels []string
	series sync.Map // valuesKey -> *atomic.Uint64
}

// Inc 按注册顺序的标签值递增。
func (c *Counter) Inc(vals ...string) {
	c.add(1, vals...)
}

func (c *Counter) add(v float64, vals ...string) {
	if len(vals) != len(c.labels) {
		panic(fmt.Sprintf("obs: counter %s expects %d label values, got %d", c.name, len(c.labels), len(vals)))
	}
	key := labelKey(vals)
	val, ok := c.series.Load(key)
	if !ok {
		val, _ = c.series.LoadOrStore(key, &atomic.Uint64{})
	}
	fv := val.(*atomic.Uint64)
	fv.Add(uint64(v))
}

// Gauge 是可升降仪表。
type Gauge struct {
	name   string
	help   string
	labels []string
	series sync.Map
}

// Set 按注册顺序的标签值设置。
func (g *Gauge) Set(v float64, vals ...string) {
	if len(vals) != len(g.labels) {
		panic(fmt.Sprintf("obs: gauge %s expects %d label values, got %d", g.name, len(g.labels), len(vals)))
	}
	key := labelKey(vals)
	val, ok := g.series.Load(key)
	if !ok {
		val, _ = g.series.LoadOrStore(key, &gaugeVal{})
	}
	gv := val.(*gaugeVal)
	gv.mu.Lock()
	gv.val = v
	gv.mu.Unlock()
}

type gaugeVal struct {
	mu  sync.Mutex
	val float64
}

// Histogram 是分桶直方图（Prometheus 标准桶 + sum/count）。
type Histogram struct {
	name    string
	help    string
	labels  []string
	buckets []float64
	series  sync.Map // valuesKey -> *histoSeries
}

type histoSeries struct {
	bins    []atomic.Uint64
	count   atomic.Uint64
	sumBits atomic.Uint64 // math.Float64bits(sum)
}

func (hs *histoSeries) addSum(v float64) {
	for {
		old := hs.sumBits.Load()
		next := math.Float64bits(math.Float64frombits(old) + v)
		if hs.sumBits.CompareAndSwap(old, next) {
			return
		}
	}
}

// Observe 记录一个观测值。
func (h *Histogram) Observe(v float64, vals ...string) {
	if len(vals) != len(h.labels) {
		panic(fmt.Sprintf("obs: histogram %s expects %d label values, got %d", h.name, len(h.labels), len(vals)))
	}
	key := labelKey(vals)
	val, ok := h.series.Load(key)
	if !ok {
		val, _ = h.series.LoadOrStore(key, newHistoSeries(len(h.buckets)))
	}
	hs := val.(*histoSeries)
	for i, ub := range h.buckets {
		if v <= ub {
			hs.bins[i].Add(1)
			break
		}
	}
	hs.count.Add(1)
	hs.addSum(v)
}

func newHistoSeries(bins int) *histoSeries {
	return &histoSeries{bins: make([]atomic.Uint64, bins)}
}

func labelKey(pairs []string) string {
	return strings.Join(pairs, "\x00")
}

// Counter 注册；labelNames 声明标签名（低基数，构造期确定）。
func (r *Registry) Counter(name, help string, labelNames ...string) *Counter {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.counters[name]; ok {
		return c
	}
	c := &Counter{name: name, help: help, labels: labelNames}
	r.counters[name] = c
	return c
}

// Gauge 注册。
func (r *Registry) Gauge(name, help string, labelNames ...string) *Gauge {
	r.mu.Lock()
	defer r.mu.Unlock()
	if g, ok := r.gauges[name]; ok {
		return g
	}
	g := &Gauge{name: name, help: help, labels: labelNames}
	r.gauges[name] = g
	return g
}

// Histogram 注册；buckets 为空用默认桶。
func (r *Registry) Histogram(name, help string, buckets []float64, labelNames ...string) *Histogram {
	r.mu.Lock()
	defer r.mu.Unlock()
	if h, ok := r.histos[name]; ok {
		return h
	}
	if len(buckets) == 0 {
		buckets = DefaultBuckets
	}
	h := &Histogram{name: name, help: help, labels: labelNames, buckets: buckets}
	r.histos[name] = h
	return h
}

// DefaultBuckets 是 HTTP 时延默认桶（秒）。
var DefaultBuckets = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// RenderGauge 按 Prometheus 文本格式渲染单值 gauge（module 健康等静态上报）。
func RenderGauge(name, help string, labels string, value float64) string {
	return fmt.Sprintf("# HELP %s %s\n# TYPE %s gauge\n%s%s %s\n", name, help, name, name, labels, formatFloat(value))
}

func formatFloat(v float64) string {
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return fmt.Sprintf("%d", int64(v))
	}
	return fmt.Sprintf("%g", v)
}

// RenderMetrics 输出注册表全部序列（Prometheus 文本格式）。
func (r *Registry) RenderMetrics() string {
	var b strings.Builder
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, name := range sortedNames(r.counters) {
		c := r.counters[name]
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s counter\n", name, c.help, name)
		c.series.Range(func(k, v any) bool {
			fv := v.(*atomic.Uint64)
			fmt.Fprintf(&b, "%s%s %d\n", name, promLabels(c.labels, k.(string)), fv.Load())
			return true
		})
	}
	for _, name := range sortedNames(r.gauges) {
		g := r.gauges[name]
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n", name, g.help, name)
		g.series.Range(func(k, v any) bool {
			gv := v.(*gaugeVal)
			gv.mu.Lock()
			val := gv.val
			gv.mu.Unlock()
			fmt.Fprintf(&b, "%s%s %s\n", name, promLabels(g.labels, k.(string)), formatFloat(val))
			return true
		})
	}
	for _, name := range sortedNames(r.histos) {
		h := r.histos[name]
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s histogram\n", name, h.help, name)
		h.series.Range(func(k, v any) bool {
			hs := v.(*histoSeries)
			lbls := promLabels(h.labels, k.(string))
			cum := uint64(0)
			for i, ub := range h.buckets {
				cum += hs.bins[i].Load()
				fmt.Fprintf(&b, "%s_bucket%s %d\n", name, injectLE(lbls, formatFloat(ub)), cum)
			}
			fmt.Fprintf(&b, "%s_bucket%s %d\n", name, injectLE(lbls, "+Inf"), hs.count.Load())
			fmt.Fprintf(&b, "%s_sum%s %s\n", name, lbls, formatFloat(math.Float64frombits(hs.sumBits.Load())))
			fmt.Fprintf(&b, "%s_count%s %d\n", name, lbls, hs.count.Load())
			return true
		})
	}
	return b.String()
}

// promLabels 把标签名+值还原为 {n1="v1",...} 形式。
func promLabels(names []string, key string) string {
	if len(names) == 0 {
		return ""
	}
	vals := strings.Split(key, "\x00")
	var b strings.Builder
	b.WriteByte('{')
	for i, name := range names {
		if i > 0 {
			b.WriteByte(',')
		}
		v := ""
		if i < len(vals) {
			v = vals[i]
		}
		fmt.Fprintf(&b, "%s=%q", name, v)
	}
	b.WriteByte('}')
	return b.String()
}

// injectLE 在既有标签串末尾追加 le 标签（Prometheus 对标签顺序不敏感，
// 惯例 le 置于末尾）。
func injectLE(labels, le string) string {
	if labels == "" || labels == "{}" {
		return fmt.Sprintf("{le=%q}", le)
	}
	inner := labels[1 : len(labels)-1]
	return fmt.Sprintf("{%s,le=%q}", inner, le)
}

func sortedNames[T any](m map[string]T) []string {
	out := make([]string, 0, len(m))
	for n := range m {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}
