// Package analyzer implements gGo's deterministic architecture and safety gates (GGO001..GGO014).
package analyzer

type Severity string

const (
	SevError Severity = "error"
	SevWarn  Severity = "warn"
	SevOff   Severity = "off"
)

func (s Severity) Failing() bool { return s == SevError }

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
