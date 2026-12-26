package obs

import (
	"net/http"
	"net/http/httptest"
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
	if !strings.Contains(out, "ggo_zero_label_total 1") {
		t.Fatalf("expected zero-label series in output, got:\n%s", out)
	}
}

func TestMetricsValidPrometheusAndSubMsSum(t *testing.T) {
	t.Run("RenderGauge puts name before labels", func(t *testing.T) {
		out := RenderGauge("ggo_module_up", "module health", `{module="orders"}`, 1)
		want := `ggo_module_up{module="orders"} 1`
		if !strings.Contains(out, want) {
			t.Fatalf("RenderGauge = %q, want substring %q", out, want)
		}
	})

	t.Run("zero-label histogram has no leading comma in le label", func(t *testing.T) {
		reg := NewRegistry()
		h := reg.Histogram("ggo_zero_label_seconds", "zero label hist", []float64{0.005, 0.1})
		h.Observe(0.0005)
		out := reg.RenderMetrics()
		if strings.Contains(out, "{,le=") {
			t.Fatalf("invalid Prometheus syntax with leading comma:\n%s", out)
		}
		if !strings.Contains(out, `ggo_zero_label_seconds_bucket{le="0.005"} 1`) {
			t.Fatalf("missing valid bucket line:\n%s", out)
		}
		if !strings.Contains(out, `ggo_zero_label_seconds_sum 0.0005`) {
			t.Fatalf("sub-ms observation truncated to zero:\n%s", out)
		}
	})

	t.Run("single empty label value is preserved", func(t *testing.T) {
		reg := NewRegistry()
		c := reg.Counter("ggo_empty_val_total", "empty value", "env")
		c.Inc("")
		out := reg.RenderMetrics()
		if !strings.Contains(out, `ggo_empty_val_total{env=""} 1`) {
			t.Fatalf("empty label value dropped:\n%s", out)
		}
	})

	t.Run("Gauge.Add panics on label count mismatch", func(t *testing.T) {
		reg := NewRegistry()
		g := reg.Gauge("ggo_mismatch_gauge", "mismatch", "route")
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic on label mismatch in Gauge.Add")
			}
		}()
		g.Add(1, "/a", "extra")
	})

	t.Run("HTTPMetricsMiddleware normalizes unknown method to OTHER", func(t *testing.T) {
		reg := NewRegistry()
		mw, err := HTTPMetricsMiddleware(HTTPMetricsConfig{
			Registry: reg,
			Route:    func(*http.Request) string { return "/x" },
		})
		if err != nil {
			t.Fatalf("HTTPMetricsMiddleware: %v", err)
		}
		h := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		}))
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("FOOBAR_CUSTOM", "/x", nil))
		out := reg.RenderMetrics()
		if strings.Contains(out, "FOOBAR_CUSTOM") {
			t.Fatalf("unbounded method leaked into metrics:\n%s", out)
		}
		if !strings.Contains(out, `ggo_http_requests_total{method="OTHER",route="/x",status_class="2xx"} 1`) {
			t.Fatalf("expected OTHER method series:\n%s", out)
		}
	})
}
