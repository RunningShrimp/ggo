package promobs_test

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/RunningShrimp/ggo/contrib/obs/prom"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

func TestMetricsSPI(t *testing.T) {
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component {
		m, err := promobs.NewMetrics(promobs.WithGoCollectors(false))
		if err != nil {
			t.Fatal(err)
		}
		h := m.Handler()
		c, err := host.NewFuncComponent(host.WithFuncName("metrics"), host.WithHealth(func(ctx context.Context) error {
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/metrics", nil))
			if w.Code != 200 || !strings.Contains(w.Body.String(), "http_requests_in_flight 0") {
				return fmt.Errorf("unexpected scrape response %d: %s", w.Code, w.Body)
			}
			return nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		return c
	})
}
