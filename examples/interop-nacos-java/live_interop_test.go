//go:build interop_live

package interopnacosjava

import (
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/kit/client"
	"google.golang.org/grpc/codes"
)

const (
	liveLane    = "gray-a"
	liveTenant  = "tenant-17"
	liveBaggage = "ggo.swimlane=" + liveLane + ",ggo.tenant=" + liveTenant
)

// TestLiveNacosJavaInterop uses the two real services in the Pod or Compose fixture.
func TestLiveNacosJavaInterop(t *testing.T) {
	d := startLiveDrill(t)
	var java, goAddr string
	var grpcPort int
	waitLive(t, "Go discovers Spring Cloud Alibaba and both Go transports", 30*time.Second, func() error {
		var err error
		java, goAddr, grpcPort, err = d.discover(t.Context())
		return err
	})
	t.Logf("Go discovered Java %s, Go primary %s, grpc.port %d", java, goAddr, grpcPort)
	ctx, span := d.tp.TracerProvider().Tracer("interop").Start(t.Context(), "go-java-go")
	defer span.End()
	ctx = client.ContextWithBaggage(ctx, map[string]string{client.BaggageKeySwimlane: liveLane})
	ctx = contract.ContextWithTenant(ctx, liveTenant)
	d.checkLanes(t, ctx, goAddr, grpcPort)
	wantTrace := span.SpanContext().TraceID().String()
	waitLive(t, "Java discovers Go and relays the W3C trace", 30*time.Second, func() error {
		var echo liveRelay
		if err := liveGet(ctx, d.client, java+"/relay", &echo); err != nil {
			return err
		}
		return echo.check(wantTrace, goAddr, grpcPort, 100)
	})
	t.Logf("Go -> Spring Cloud Alibaba -> Go trace_id=%s baggage=%s", wantTrace, liveBaggage)
	d.checkLimits(t, goAddr, grpcPort, http.StatusOK, codes.OK)
	d.publishRules(t, 0)
	d.checkLimits(t, goAddr, grpcPort, http.StatusTooManyRequests, codes.ResourceExhausted)
	d.publishRules(t, -1)
	waitLive(t, "invalid Sentinel snapshot rejected", 20*time.Second, func() error {
		if !d.ruleRejected.Load() {
			return errors.New("no Sentinel rejection observed")
		}
		return nil
	})
	d.checkLimits(t, goAddr, grpcPort, http.StatusTooManyRequests, codes.ResourceExhausted)
	d.publishRules(t, 1000)
	d.checkLimits(t, goAddr, grpcPort, http.StatusOK, codes.OK)
	t.Log("Sentinel via Nacos: allow -> HTTP 429 / gRPC RESOURCE_EXHAUSTED -> rejected -1 and retained block -> allow")
	d.publish(t, 2, 200)
	waitLive(t, "valid configuration", 20*time.Second, func() error { return d.checkConfig(t.Context(), goAddr, 2, 200) })
	d.publish(t, 3, -1)
	waitLive(t, "invalid configuration rejected", 20*time.Second, func() error {
		if !d.rejected.Load() {
			return errors.New("no validation rejection observed")
		}
		return d.checkConfig(t.Context(), goAddr, 2, 200)
	})
	d.publish(t, 4, 100)
	waitLive(t, "configuration rollback", 20*time.Second, func() error { return d.checkConfig(t.Context(), goAddr, 4, 100) })
	t.Log("Nacos configuration 100 -> 200 -> rejected -1 and retained 200 -> 100")

	// Start a request before shutdown and keep it open until Java has observed deregistration.
	inflight := make(chan error, 1)
	go func() {
		defer func() {
			if rec := recover(); rec != nil {
				inflight <- fmt.Errorf("inflight request panic: %v", rec)
			}
		}()
		inflight <- liveGet(t.Context(), d.client, goAddr+"/hold", nil)
	}()
	select {
	case <-d.entered:
	case err := <-inflight:
		t.Fatalf("request ended before shutdown: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("request did not reach Go")
	}
	d.stop()
	waitLive(t, "deregister before HTTP shutdown", 12*time.Second, func() error {
		var count int
		if err := liveGet(t.Context(), d.client, java+"/instances", &count); err != nil {
			return err
		}
		if count != 0 || d.host.Ready() {
			return fmt.Errorf("Java still sees %d instances, ready=%t", count, d.host.Ready())
		}
		return d.checkConfig(t.Context(), goAddr, 4, 100)
	})
	d.release()
	select {
	case err := <-inflight:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("inflight request did not complete")
	}
	d.wait(t)
	if err := liveGet(t.Context(), &http.Client{Timeout: time.Second}, goAddr+"/probe", nil); err == nil {
		t.Fatal("HTTP still serving after shutdown")
	}
	t.Log("Java observed deregistration before HTTP drain, in-flight request completed")
}

func TestLiveRelayContract(t *testing.T) {
	valid := liveRelay{JavaTrace: "0123456789abcdef0123456789abcdef", GoTrace: "0123456789abcdef0123456789abcdef", Endpoint: "http://127.0.0.1:8080", GrpcPort: 9090, MaxItems: 100}
	valid.JavaBaggage, valid.GoLane, valid.GoTenant = liveBaggage, liveLane, ""
	for _, tc := range []struct {
		name   string
		change func(*liveRelay)
	}{
		{"Java lost trace", func(r *liveRelay) { r.JavaTrace = "" }},
		{"Go lost trace", func(r *liveRelay) { r.GoTrace = "" }},
		{"Java lost baggage", func(r *liveRelay) { r.JavaBaggage = "" }},
		{"Go crossed swimlanes", func(r *liveRelay) { r.GoLane = "base" }},
		{"Go accepted untrusted baggage tenant", func(r *liveRelay) { r.GoTenant = liveTenant }},
		{"wrong endpoint", func(r *liveRelay) { r.Endpoint = "http://127.0.0.1:9090" }},
		{"missing grpc.port", func(r *liveRelay) { r.GrpcPort = 0 }},
		{"stale config", func(r *liveRelay) { r.MaxItems = -1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := valid
			tc.change(&got)
			if got.check(valid.GoTrace, valid.Endpoint, valid.GrpcPort, valid.MaxItems) == nil {
				t.Fatal("accepted mismatched relay")
			}
		})
	}
	if err := valid.check(valid.GoTrace, valid.Endpoint, valid.GrpcPort, valid.MaxItems); err != nil {
		t.Fatal(err)
	}
}
