package analyzer

import (
	"golang.org/x/tools/go/analysis/analysistest"
	"testing"
)

func distributedRule(t *testing.T, id string, pkgs ...string) {
	t.Helper()
	analysistest.Run(t, testdataDir(t), findAnalyzer(t, All(), id), pkgs...)
}
func TestGGO010_ExplicitTransportPolicy(t *testing.T) { distributedRule(t, "GGO010", "ggo010") }
func TestGGO011_WithinTxOutbound(t *testing.T)        { distributedRule(t, "GGO011", "ggo011") }
func TestGGO012_RiverInsertTxNotFlagged(t *testing.T) { distributedRule(t, "GGO012", "ggo012") }
func TestGGO012_OutboxEnqueueNotFlagged(t *testing.T) {
	distributedRule(t, "GGO012", "ggo012/outboxcase")
}
func TestGGO013_PooledContextCaptureFlagged(t *testing.T) { distributedRule(t, "GGO013", "ggo013") }
func TestGGO013_WaitGroupGoAllowed(t *testing.T)          { distributedRule(t, "GGO013", "ggo013/managed") }
func TestGGO014_RoutePatternAllowed(t *testing.T)         { distributedRule(t, "GGO014", "ggo014") }

func TestDistributedFixes(t *testing.T) {
	rules := DefaultConfig().Rules
	for id, sev := range map[string]Severity{"GGO010": SevError, "GGO011": SevWarn, "GGO012": SevWarn, "GGO013": SevError, "GGO014": SevWarn} {
		if rules[id] != sev || ruleFixFor(id) == "" {
			t.Errorf("%s has severity %q, fix %q", id, rules[id], ruleFixFor(id))
		}
	}
}
