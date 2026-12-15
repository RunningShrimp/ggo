// Package analyzer implements the deterministic architecture-boundary and
// safety gates of the gGo framework (docs/harness-and-boundaries.md §3).
//
// Rules GGO001..GGO009 are go/analysis analyzers driven by AST + type
// information. The package adds three pieces on top of the bare analyzers:
//
//   - a configuration surface (ggo.yaml, subset parser in config.go),
//   - a baseline / allowlist mechanism with anti-drift fingerprints
//     (baseline.go), and
//   - diff/audit execution over a package graph (run.go).
//
// analyzer/ is Layer 2 tooling: it MUST NOT be imported by core/ or kit/*
// runtime paths.
package analyzer

import "encoding/json"

// Severity classifies a violation. Only "error" severities fail the gate;
// "warn" entries are reported but do not flip `passed`.
type Severity string

const (
	SevError Severity = "error"
	SevWarn  Severity = "warn"
	SevOff   Severity = "off"
)

// Failing reports whether this severity blocks the gate.
func (s Severity) Failing() bool { return s == SevError }

// Violation is one analyzer finding, rendered in the machine-parsable
// "报错即 Prompt" shape required by docs/harness-and-boundaries.md §3.3.
type Violation struct {
	Rule         string `json:"rule"`
	Severity     string `json:"severity"`
	Path         string `json:"path"`
	Line         int    `json:"line"`
	Column       int    `json:"column"`
	Reason       string `json:"reason"`
	Context      string `json:"context"`
	SuggestedFix string `json:"suggested_fix"`
}

// Fingerprint is the drift-resistant baseline key defined in
// docs/design/03-harness-tooling-design.md §2.3:
//
//	sha256(rule_id + "|" + relative_path + "|" + enclosing_func_name + "|" + normalized_ast_snippet)
type Fingerprint struct {
	Rule      string `json:"rule"`
	Path      string `json:"path"`
	Enclosing string `json:"enclosing_func"`
	Snippet   string `json:"normalized_snippet"`
	Hash      string `json:"fingerprint"`
}

// Report is the strict JSON document printed by `ggo check --format=json`.
type Report struct {
	Tool       string      `json:"tool"`
	Mode       string      `json:"mode"`
	Passed     bool        `json:"passed"`
	Violations []Violation `json:"violations"`
	Truncated  bool        `json:"truncated,omitempty"`
	Total      int         `json:"total"`
	// PruneHints lists baseline fingerprints that no longer match any live
	// violation (the ratchet can be tightened).
	PruneHints []string `json:"prune_hints,omitempty"`
}

const toolName = "ggo-analyzer"

// Marshal renders a report with deterministic field defaults (violations
// always non-null so callers can index safely).
func (r Report) Marshal() []byte {
	if r.Violations == nil {
		r.Violations = []Violation{}
	}
	b, err := json.Marshal(r)
	if err != nil {
		// Report is a plain data structure; marshalling cannot fail.
		panic(err)
	}
	return b
}
