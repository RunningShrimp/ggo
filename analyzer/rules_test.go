package analyzer

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
)

// testdataDir resolves the fixture root to an absolute path — recent x/tools
// analysistest versions feed it to the go tool as GOPATH, which rejects
// relative entries.
func testdataDir(t *testing.T) string {
	t.Helper()
	abs, err := filepath.Abs("testdata")
	if err != nil {
		t.Fatal(err)
	}
	return abs
}

// ruleFixtures maps every rule to the fixture package that carries its want
// comments. Each fixture holds the wants of exactly one rule: analysistest
// runs a single analyzer per Run call, so shared fixtures would leave the
// other rules' expectations unmatched.
var ruleFixtures = map[string]string{
	"GGO001": "ggo/internal/modules/order",
	"GGO002": "ggo/rules/ggo002",
	"GGO003": "ggo/internal/modules/pay",
	"GGO004": "ggo/rules/ggo004",
	"GGO005": "ggo/rules/ggo005",
	"GGO006": "ggo/rules/ggo006",
	"GGO007": "ggo/rules/ggo007",
	"GGO008": "ggo/rules/ggo008",
	"GGO009": "ggo/rules/ggo009",
}

// TestRules runs every built-in analyzer over its own fixture package. The
// module fixtures need the framework-local import root, so the flags are
// pinned to the testdata layout before the run.
func TestRules(t *testing.T) {
	setFlag(t, ggo001, "modules-root", "ggo/internal/modules")
	setFlag(t, ggo001, "allowed-shared", "ggo/internal/platform")
	setFlag(t, ggo003, "modules-root", "ggo/internal/modules")
	setFlag(t, ggo009, "hot-packages", "ggo/rules/ggo009")

	for _, a := range All() {
		a := a
		pkg, ok := ruleFixtures[a.Name]
		if !ok {
			t.Fatalf("no fixture registered for %s", a.Name)
		}
		t.Run(a.Name, func(t *testing.T) {
			analysistest.Run(t, testdataDir(t), a, pkg)
		})
	}
}

func setFlag(t *testing.T, a *analysis.Analyzer, name, value string) {
	t.Helper()
	if err := a.Flags.Set(name, value); err != nil {
		t.Fatalf("flag %s: %v", name, err)
	}
}
