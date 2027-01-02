package recipes

import (
	"context"
	"errors"

	business "github.com/RunningShrimp/ggo/examples/recipes/contract"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"
)

type propagator struct{}

type actor struct {
	Subject string   `json:"subject"`
	Roles   []string `json:"roles"`
}

// Use a fixed order during replay, independent of Go map iteration.
type field struct {
	name  string
	value any
}

func headerFields(in *business.WorkflowEnvelope, p *actor) []field {
	return []field{
		{"ggo-principal", p}, {"ggo-tenant", &in.Tenant},
		{"traceparent", &in.TraceParent}, {"Idempotency-Key", &in.IdempotencyKey},
	}
}

func writeHeaders(w workflow.HeaderWriter, ctx interface{ Value(any) any }) error {
	in, err := envelope(ctx)
	if err != nil {
		return err
	}
	for _, f := range headerFields(&in, &actor{in.Subject, in.Roles}) {
		p, err := converter.GetDefaultDataConverter().ToPayload(f.value)
		if err != nil {
			return err
		}
		w.Set(f.name, p)
	}
	return nil
}

func readHeaders(r workflow.HeaderReader) (business.WorkflowEnvelope, error) {
	var in business.WorkflowEnvelope
	var p actor
	for _, f := range headerFields(&in, &p) {
		payload, ok := r.Get(f.name)
		invalid := !ok || payload == nil || len(payload.Data) > 8192 ||
			converter.GetDefaultDataConverter().FromPayload(payload, f.value) != nil
		if invalid {
			return in, errors.New("invalid workflow header " + f.name)
		}
	}
	in.Subject, in.Roles = p.Subject, p.Roles
	return in, validate(in)
}

func (propagator) Inject(ctx context.Context, w workflow.HeaderWriter) error {
	return writeHeaders(w, ctx)
}

func (propagator) Extract(ctx context.Context, r workflow.HeaderReader) (context.Context, error) {
	in, err := readHeaders(r)
	if err != nil {
		return ctx, err
	}
	return restore(ctx, in), nil
}

func (propagator) InjectFromWorkflow(ctx workflow.Context, w workflow.HeaderWriter) error {
	return writeHeaders(w, ctx)
}

func (propagator) ExtractToWorkflow(ctx workflow.Context, r workflow.HeaderReader) (workflow.Context, error) {
	in, err := readHeaders(r)
	if err != nil {
		return ctx, err
	}
	return workflow.WithValue(ctx, envelopeKey{}, in), nil
}

func activityError(err error) error {
	if err == nil {
		return nil
	}
	kind, terminal := failure(err)
	if terminal {
		return temporal.NewNonRetryableApplicationError(kind.String(), kind.DefaultCode(), nil)
	}
	return temporal.NewApplicationError(kind.String(), kind.DefaultCode())
}
