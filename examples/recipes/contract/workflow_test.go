package contract

import (
	"encoding/json"
	"maps"
	"testing"
)

// The fields below form the entire durable identity snapshot.
func TestWorkflowEnvelope_HistoryAllowlist(t *testing.T) {
	env := WorkflowEnvelope{Tenant: "north", Subject: "alice", Roles: []string{"buyer"}, TraceParent: "parent", IdempotencyKey: "receipt-1"}
	body, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"tenant": "\"north\"", "subject": "\"alice\"", "roles": "[\"buyer\"]", "traceparent": "\"parent\"", "idempotency_key": "\"receipt-1\""}
	if !maps.EqualFunc(fields, want, func(a json.RawMessage, b string) bool { return string(a) == b }) {
		t.Fatalf("unexpected history fields %s", body)
	}
}
