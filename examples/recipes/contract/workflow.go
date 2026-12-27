// Package contract contains the business data permitted in durable history.
package contract

// WorkflowEnvelope is a minimal snapshot. Sensitive operations must reauthorize
// the subject against current policy before performing a side effect.
type WorkflowEnvelope struct {
	Tenant         string   `json:"tenant"`
	Subject        string   `json:"subject"`
	Roles          []string `json:"roles"`
	TraceParent    string   `json:"traceparent"`
	IdempotencyKey string   `json:"idempotency_key"`
}
