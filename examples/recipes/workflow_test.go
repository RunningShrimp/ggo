package recipes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	business "github.com/RunningShrimp/ggo/examples/recipes/contract"
	restate "github.com/restatedev/sdk-go"
	"github.com/restatedev/sdk-go/ingress"
	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"
)

const traceParent = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
const secret = "Bearer private-access-token"

func trusted(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	p := contract.Principal{Subject: "alice", Tenant: "north", Roles: []string{"buyer"}, Claims: map[string]any{"Authorization": secret}}
	ctx = contract.ContextWithPrincipal(ctx, p)
	ctx = contract.ContextWithTraceID(ctx, traceParent[3:35])
	ctx, err := prepareWorkflow(ctx, traceParent, "north.alice.receipt-1")
	if err != nil {
		t.Fatal(err)
	}
	return ctx
}

func TestWorkflow_RejectMissingOrUntrustedInput(t *testing.T) {
	for _, tc := range []struct {
		p          contract.Principal
		trace, key string
	}{
		{contract.Principal{}, traceParent, "key"},
		{contract.Principal{Subject: "alice", Tenant: "south"}, traceParent, "key"},
		{contract.Principal{Subject: secret, Tenant: "north"}, traceParent, "key"},
		{contract.Principal{Subject: "alice", Tenant: "north", Roles: []string{secret}}, traceParent, "key"},
		{contract.Principal{Subject: "alice", Tenant: "north"}, secret, "key"},
		{contract.Principal{Subject: "alice", Tenant: "north"}, traceParent, secret},
	} {
		ctx := contract.ContextWithTenant(contract.ContextWithPrincipal(t.Context(), tc.p), "north")
		if _, err := prepareWorkflow(ctx, tc.trace, tc.key); err == nil || strings.Contains(err.Error(), secret) {
			t.Fatalf("unsafe input accepted or echoed: %v", err)
		}
	}
}

type headers map[string]*commonpb.Payload

func (h headers) Set(k string, v *commonpb.Payload)      { h[k] = v }
func (h headers) Get(k string) (*commonpb.Payload, bool) { v, ok := h[k]; return v, ok }
func (h headers) ForEachKey(f func(string, *commonpb.Payload) error) error {
	for k, v := range h {
		if err := f(k, v); err != nil {
			return err
		}
	}
	return nil
}

func TestTemporal_ContextPropagatorRoundTrip(t *testing.T) {
	h := headers{}
	var p workflow.ContextPropagator = propagator{}
	if err := p.Inject(trusted(t, t.Context()), h); err != nil {
		t.Fatal(err)
	}
	if len(h) != 4 {
		t.Fatalf("unexpected headers: %v", h)
	}
	for _, k := range []string{"ggo-principal", "ggo-tenant", "traceparent", "Idempotency-Key"} {
		if h[k] == nil || bytes.Contains(h[k].Data, []byte(secret)) {
			t.Fatalf("missing or unsafe %s", k)
		}
	}
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.SetContextPropagators([]workflow.ContextPropagator{p})
	env.SetHeader(&commonpb.Header{Fields: h})
	readActivity := func(ctx context.Context) (string, error) {
		principal, ok := contract.PrincipalFromContext(ctx)
		if !ok || principal.Subject != "alice" || !reflect.DeepEqual(principal.Roles, []string{"buyer"}) || len(principal.Claims) > 0 || contract.TenantFromContext(ctx) != "north" || contract.TraceIDFromContext(ctx) != traceParent[3:35] {
			return "", errors.New("lost or unsafe activity context")
		}
		return ctx.Value(envelopeKey{}).(business.WorkflowEnvelope).IdempotencyKey, nil
	}
	// Register a named activity to exercise the SDK's workflow-to-activity propagation.
	env.RegisterActivityWithOptions(readActivity, activity.RegisterOptions{Name: "receipt-context"})
	env.ExecuteWorkflow(func(ctx workflow.Context) (string, error) {
		ctx = workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
		var key string
		err := workflow.ExecuteActivity(ctx, "receipt-context").Get(ctx, &key)
		return key, err
	})
	if err := env.GetWorkflowError(); err != nil {
		t.Fatal(err)
	}
	var key string
	if err := env.GetWorkflowResult(&key); err != nil || key != "north.alice.receipt-1" {
		t.Fatalf("activity result %q %v", key, err)
	}
	delete(h, "ggo-tenant")
	if _, err := p.Extract(t.Context(), h); err == nil {
		t.Fatal("missing tenant accepted")
	}
}

func TestWorkflow_ErrorMapping(t *testing.T) {
	for _, kind := range []contract.ErrorKind{contract.KindInvalidArgument, contract.KindUnauthenticated, contract.KindForbidden, contract.KindNotFound, contract.KindConflict, contract.KindRateLimited, contract.KindUnavailable, contract.KindInternal} {
		err := fmt.Errorf("outer: %w", contract.NewError(kind, secret, secret).WithCause(errors.New(secret)))
		terminal := kind != contract.KindUnavailable && kind != contract.KindRateLimited && kind != contract.KindInternal
		app, ok := errors.AsType[*temporal.ApplicationError](activityError(err))
		if !ok || app.NonRetryable() != terminal || app.Type() != kind.DefaultCode() || strings.Contains(app.Error(), secret) || app.Unwrap() != nil {
			t.Fatalf("Temporal kind %v: %v", kind, app)
		}
		re := restateError(err)
		if restate.IsTerminalError(re) != terminal || restate.IsRetryableError(re) == terminal || strings.Contains(re.Error(), secret) {
			t.Fatalf("Restate kind %v: %v", kind, re)
		}
	}
	if activityError(nil) != nil || restateError(nil) != nil {
		t.Fatal("nil mapped to failure")
	}
}

type runtimeVerifier struct{}

func (runtimeVerifier) Verify(_ context.Context, r *http.Request) (contract.Principal, error) {
	if r.Header.Get("Authorization") == "ordinary-user" {
		return contract.Principal{Subject: "alice"}, nil
	}
	if r.Header.Get("Authorization") != secret {
		return contract.Principal{}, contract.NewError(contract.KindUnauthenticated, "", "missing service identity")
	}
	return contract.Principal{Subject: "restate-runtime"}, nil
}

func TestRestate_ProtectedDiscoveryAndSafeIngress(t *testing.T) {
	s, err := httpx.New(httpx.WithAuthVerifier(runtimeVerifier{}))
	if err != nil {
		t.Fatal(err)
	}
	if err := mountRestate(s, func(context.Context, string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.Build(); err != nil {
		t.Fatal(err)
	}
	for _, auth := range []bool{false, true} {
		req := httptest.NewRequest(http.MethodGet, "/restate/discover", nil)
		req.Header.Set("Accept", "application/vnd.restate.endpointmanifest.v3+json")
		if auth {
			req.Header.Set("Authorization", secret)
		}
		w := httptest.NewRecorder()
		s.ServeHTTP(w, req)
		if (!auth && w.Code != 401) || (auth && (w.Code != 200 || !strings.Contains(w.Body.String(), "Receipts"))) {
			t.Fatalf("discovery auth=%t status=%d body=%s", auth, w.Code, w.Body.String())
		}
	}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || bytes.Contains(body, []byte(secret)) || r.Header.Get("Authorization") != "" {
			t.Error("credential leaked to ingress")
		}
		var in business.WorkflowEnvelope
		if err := json.Unmarshal(body, &in); err != nil || r.URL.Path != "/Receipts/Send" || r.Header.Get("Idempotency-Key") != "north.alice.receipt-1" || r.Header.Get("Traceparent") != traceParent || in.Tenant != "north" || in.Subject != "alice" || in.TraceParent != traceParent {
			t.Errorf("request %v %v %s", r.URL, r.Header, body)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("true"))
	}))
	defer ts.Close()
	client := ingress.NewClient(ts.URL)
	if ok, err := submitReceipt(trusted(t, t.Context()), client); err != nil || !ok {
		t.Fatalf("ingress: %v %v", ok, err)
	}
}

func TestRestate_RejectOrdinaryPrincipal(t *testing.T) {
	s, err := httpx.New(httpx.WithAuthVerifier(runtimeVerifier{}))
	if err != nil {
		t.Fatal(err)
	}
	if err := mountRestate(s, func(context.Context, string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.Build(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/restate/discover", nil)
	req.Header.Set("Accept", "application/vnd.restate.endpointmanifest.v3+json")
	req.Header.Set("Authorization", "ordinary-user")
	w := httptest.NewRecorder()
	s.ServeHTTP(w, req)
	if w.Code != 403 {
		t.Fatalf("ordinary principal reached runtime endpoint: status %d", w.Code)
	}
}
