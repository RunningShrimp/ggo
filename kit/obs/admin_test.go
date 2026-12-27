package obs

import (
	"context"
	"github.com/RunningShrimp/ggo/core/host"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

type countedProbe struct{ calls atomic.Int32 }

func (*countedProbe) Name() string                   { return "probe" }
func (p *countedProbe) Health(context.Context) error { p.calls.Add(1); return nil }
func TestAdminReadyzFollowsHostReadyGate(t *testing.T) {
	if _, err := NewAdminServer(WithReadinessGate(nil)); err == nil {
		t.Fatal("nil gate")
	}
	p := new(countedProbe)
	hr, err := host.NewHealthRunner(host.WithHealthComponents(p))
	if err != nil {
		t.Fatal(err)
	}
	var ready bool
	a, err := NewAdminServer(WithHealthRunner(hr), WithReadinessGate(func() bool { return ready }))
	if err != nil {
		t.Fatal(err)
	}
	for _, state := range []bool{false, true, false} {
		ready = state
		w := httptest.NewRecorder()
		a.srv.Handler.ServeHTTP(w, httptest.NewRequest("GET", "/readyz", nil))
		if !state && (w.Code != 503 || !strings.Contains(w.Body.String(), `"status":"draining"`) || !strings.Contains(w.Body.String(), `"ready":false`)) {
			t.Fatalf("gate %d %s", w.Code, w.Body.String())
		}
		if state && w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	if n := p.calls.Load(); n != 1 {
		t.Fatalf("probes %d", n)
	}
}
