package analyzer

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
)

func testdataDir(t *testing.T) string {
	t.Helper()
	abs, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

func TestRules(t *testing.T) {
	ruleFixtures := map[string][]string{
		"GGO001": {"ggo/internal/modules/order", "ggo/internal/modules/order/domain", "ggo/internal/modules/order/app"},
		"GGO002": {"ggo/rules/ggo002"},
		"GGO003": {"ggo/internal/modules/pay"},
		"GGO004": {"ggo/rules/ggo004"},
		"GGO005": {"ggo/rules/ggo005"},
		"GGO006": {"ggo/rules/ggo006"},
		"GGO007": {"ggo/rules/ggo007"},
		"GGO008": {"ggo/rules/ggo008"},
		"GGO009": {"ggo/rules/ggo009", "ggo/rules/ggo009/httpx", "ggo/rules/ggo009/sub/core/httpx"},
		"GGO010": {"ggo010"},
		"GGO011": {"ggo011"},
		"GGO012": {"ggo012", "ggo012/outboxcase"},
		"GGO013": {"ggo013", "ggo013/managed", "ggo013/mainpkg"},
		"GGO014": {"ggo014"},
	}
	cfg := DefaultConfig()
	cfg.ModulesRoot = "ggo/internal/modules"
	cfg.AllowedShared = []string{"ggo/internal/platform"}

	for _, a := range cfg.analyzers() {
		a := a
		pkgs, ok := ruleFixtures[a.Name]
		if !ok {
			t.Fatalf("no fixture registered for %s", a.Name)
		}
		if a.Name == "GGO009" {
			setFlag(t, a, "hot-packages", "ggo/rules/ggo009")
		}
		t.Run(a.Name, func(t *testing.T) {
			analysistest.Run(t, testdataDir(t), a, pkgs...)
		})
	}
}

func TestNoGlobalAnalyzerFlagPollution(t *testing.T) {
	a1 := findAnalyzer(t, All(), "GGO009")
	setFlag(t, a1, "hot-packages", "example.org/custom")
	a2 := findAnalyzer(t, All(), "GGO009")
	if got := a2.Flags.Lookup("hot-packages").Value.String(); got != corePkg {
		t.Fatalf("global flag pollution detected: second GGO009 has hot-packages=%q, want %q", got, corePkg)
	}
}

func TestFlagOrNilAnalyzer(t *testing.T) {
	if got := flagOr(&analysis.Pass{}, "hot-packages", "fallback"); got != "fallback" {
		t.Fatalf("flagOr with nil Analyzer = %q, want fallback", got)
	}
}

func findAnalyzer(t *testing.T, list []*analysis.Analyzer, name string) *analysis.Analyzer {
	t.Helper()
	for _, a := range list {
		if a.Name == name {
			return a
		}
	}
	t.Fatalf("analyzer %s not found", name)
	return nil
}

func setFlag(t *testing.T, a *analysis.Analyzer, name, value string) {
	t.Helper()
	if err := a.Flags.Set(name, value); err != nil {
		t.Fatalf("flag %s: %v", name, err)
	}
}
