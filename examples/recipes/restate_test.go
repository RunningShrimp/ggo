package recipes

import (
	"context"
	"encoding/json"
	"iter"
	"log/slog"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	restate "github.com/restatedev/sdk-go"
)

// The official mockable context exercises the real Run adapter with only its
// journal boundary supplied locally.
type journal struct {
	restate.MockableContext
	parent  context.Context
	request *restate.Request
	runs    int
}
type runContext struct {
	context.Context
	request *restate.Request
}

func (r runContext) Log() *slog.Logger         { return slog.Default() }
func (r runContext) Request() *restate.Request { return r.request }
func (j *journal) Request() *restate.Request   { return j.request }
func (j *journal) Run(fn func(restate.RunContext) (any, error), out any, _ ...restate.RunOption) restate.TerminalError {
	j.runs++
	v, err := fn(runContext{j.parent, j.request})
	if err != nil {
		return restate.ToTerminalError(err)
	}
	*out.(*bool) = v.(bool)
	return nil
}

type traceHeader string

func (h traceHeader) Get(k string) string { return h.ToMap()[k] }
func (h traceHeader) Iter() iter.Seq2[string, string] {
	return func(yield func(string, string) bool) { yield("traceparent", string(h)) }
}
func (h traceHeader) ToMap() map[string]string     { return map[string]string{"traceparent": string(h)} }
func (h traceHeader) MarshalJSON() ([]byte, error) { return json.Marshal(h.ToMap()) }

func TestRestate_DurableRunRestoresControlledContext(t *testing.T) {
	in, err := envelope(trusted(t, t.Context()))
	if err != nil {
		t.Fatal(err)
	}
	j := &journal{parent: t.Context(), request: &restate.Request{IdempotencyKey: in.IdempotencyKey, Headers: traceHeader(traceParent)}}
	ctx := restate.WithMockContext(j)
	calls := 0
	send := receiptHandler(func(work context.Context, key string) error {
		calls++
		p, ok := contract.PrincipalFromContext(work)
		if !ok || p.Subject != in.Subject || contract.TenantFromContext(work) != in.Tenant || !p.HasRole("buyer") || len(p.Claims) != 0 || contract.TraceIDFromContext(work) != traceParent[3:35] || key != in.IdempotencyKey {
			t.Error("lost identity, trace or idempotency key")
		}
		if d, ok := work.Deadline(); !ok || time.Until(d) > 5*time.Second {
			t.Error("unbounded side effect")
		}
		return nil
	})
	if ok, err := send(ctx, in); !ok || err != nil {
		t.Fatalf("durable run: %v %v", ok, err)
	}
	j.request.IdempotencyKey = "foreign"
	if ok, err := send(ctx, in); ok || !restate.IsTerminalError(err) {
		t.Fatal("mismatched key accepted")
	}
	j.request.IdempotencyKey = in.IdempotencyKey
	j.request.Headers = traceHeader("invalid")
	if ok, err := send(ctx, in); ok || !restate.IsTerminalError(err) {
		t.Fatal("mismatched trace accepted")
	}
	if calls != 1 || j.runs != 1 {
		t.Fatal("side effect before validation")
	}
}
