// Package analyzer implements gGo's deterministic architecture and safety gates (GGO001..GGO014).
package analyzer

// Severity represents the configured enforcement level for a rule.
type Severity string

const (
	// SevError fails the gate when a violation is reported.
	SevError Severity = "error"
	// SevWarn reports a violation without failing the gate.
	SevWarn Severity = "warn"
	// SevOff disables a rule.
	SevOff Severity = "off"
)

// Failing reports whether s causes the analyzer gate to fail.
func (s Severity) Failing() bool { return s == SevError }

// Violation describes a single diagnostic finding produced by the analyzer.
type Violation struct {
	Module       string `json:"module,omitempty"`
	Rule         string `json:"rule"`
	Severity     string `json:"severity"`
	Path         string `json:"path"`
	Line         int    `json:"line"`
	Column       int    `json:"column"`
	Reason       string `json:"reason"`
	Context      string `json:"context"`
	SuggestedFix string `json:"suggested_fix"`
}

// Report is the aggregated result returned by Run.
type Report struct {
	Tool              string      `json:"tool"`
	Mode              string      `json:"mode"`
	Passed            bool        `json:"passed"`
	Violations        []Violation `json:"violations"`
	Truncated         bool        `json:"truncated,omitempty"`
	Total             int         `json:"total"`
	PruneHints        []string    `json:"prune_hints,omitempty"`
	StaleFingerprints []string    `json:"-"`
}

const toolName = "ggo-analyzer"
