package obs

import (
	"strings"
	"testing"
)

// 回归：RenderMetrics 对零标签 Counter 曾 panic——promLabels 对空 key 做
// strings.Split 仍返回长度 1 的切片，越界访问 names[0]。
func TestRenderMetricsZeroLabelCounter(t *testing.T) {
	reg := NewRegistry()
	c := reg.Counter("ggo_zero_label_total", "counter without labels")
	c.Inc()
	out := reg.RenderMetrics()
	if !strings.Contains(out, "ggo_zero_label_total{} 1") {
		t.Fatalf("expected zero-label series in output, got:\n%s", out)
	}
}
