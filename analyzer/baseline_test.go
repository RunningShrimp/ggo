package analyzer

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func fingerprintFixture(rule, file, fn, snippet string) string {
	return violationFingerprint(rule, file, fn, snippet)
}

func TestViolationFingerprintStable(t *testing.T) {
	a := fingerprintFixture("GGO004", "internal/modules/order/service.go", "Create", "slog.ErrorContext(ctx, \"x\")")
	b := fingerprintFixture("GGO004", "internal/modules/order/service.go", "Create", "slog.ErrorContext(ctx, \"x\")")
	if a != b {
		t.Fatal("same inputs must yield the same fingerprint")
	}
	if a == fingerprintFixture("GGO004", "internal/modules/order/service.go", "Create", "changed snippet") {
		t.Fatal("snippet change must change the fingerprint (anti-drift)")
	}
	if len(a) != 64 {
		t.Fatalf("sha256 hex expected, got %d chars", len(a))
	}
}

func TestLoadBaselineMissingFile(t *testing.T) {
	b, err := LoadBaseline(t.TempDir(), ".ggo-baseline.json")
	if err != nil {
		t.Fatalf("missing baseline is not an error: %v", err)
	}
	if len(b.Entries) != 0 {
		t.Fatalf("expected empty baseline, got %+v", b.Entries)
	}
}

func TestLoadBaselineValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".ggo-baseline.json")
	// Missing mandatory fields must be rejected.
	bad := `[{"rule":"GGO004","file":"a.go","owner":"","reason":"x","expires_at":"2999-01-01T00:00:00Z","fingerprint":"f"}]`
	if err := os.WriteFile(path, []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadBaseline(dir, ".ggo-baseline.json"); err == nil {
		t.Fatal("entry with empty owner must be rejected")
	}
}

func TestApplyBaselineSuppression(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	live := Violation{Rule: "GGO004", Severity: "error", Path: "svc.go", Line: 10, Context: "slog.ErrorContext(ctx, err)"}
	other := Violation{Rule: "GGO004", Severity: "error", Path: "svc.go", Line: 99, Context: "different code"}

	fp := violationFingerprint("GGO004", "svc.go", "dup", live.Context)
	base := Baseline{Entries: []BaselineEntry{{
		Rule: "GGO004", File: "svc.go", Owner: "team-core", Reason: "pre-existing debt",
		ExpiresAt: now.AddDate(0, 1, 0).Format(time.RFC3339), Fingerprint: fp,
	}}}

	res, err := applyBaseline([]Violation{live, other}, base, map[string]string{"svc.go:10": "dup", "svc.go:99": "dup"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.violations) != 1 || res.violations[0].Line != 99 {
		t.Fatalf("only the fingerprint match must be suppressed: %+v", res.violations)
	}
	if len(res.pruneHints) != 0 {
		t.Fatalf("matched entry must not produce a prune hint: %+v", res.pruneHints)
	}

	// Drifted code changes the snippet; the baseline entry stops matching.
	drifted := Violation{Rule: "GGO004", Severity: "error", Path: "svc.go", Line: 10, Context: "refactored call"}
	res, err = applyBaseline([]Violation{drifted}, base, map[string]string{"svc.go:10": "dup"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.violations) != 1 || len(res.pruneHints) != 1 {
		t.Fatalf("drift must re-surface the violation and hint a prune: %+v", res)
	}
}

func TestApplyBaselineExpiredResurfaces(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	live := Violation{Rule: "GGO006", Severity: "warn", Path: "c.go", Line: 3, Context: "&http.Client{}"}
	fp := violationFingerprint("GGO006", "c.go", "newClient", live.Context)
	base := Baseline{Entries: []BaselineEntry{{
		Rule: "GGO006", File: "c.go", Owner: "team-core", Reason: "legacy client",
		ExpiresAt: now.Add(-24 * time.Hour).Format(time.RFC3339), Fingerprint: fp,
	}}}
	res, err := applyBaseline([]Violation{live}, base, map[string]string{"c.go:3": "newClient"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.violations) != 1 {
		t.Fatalf("expired allowlist must re-surface the violation: %+v", res.violations)
	}
}

func TestApplyBaselineNeverSuppressesCompileErrors(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	live := Violation{Rule: "GOCOMPILE", Severity: "error", Path: "broken.go", Line: 1, Context: "bad"}
	fp := violationFingerprint("GOCOMPILE", "broken.go", "", live.Context)
	base := Baseline{Entries: []BaselineEntry{{
		Rule: "GOCOMPILE", File: "broken.go", Owner: "team-core", Reason: "must not work",
		ExpiresAt: now.AddDate(1, 0, 0).Format(time.RFC3339), Fingerprint: fp,
	}}}
	res, err := applyBaseline([]Violation{live}, base, map[string]string{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.violations) != 1 || res.violations[0].Rule != "GOCOMPILE" {
		t.Fatalf("GOCOMPILE must never be suppressed by baseline: %+v", res)
	}
}

func TestLineSnippet(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.go")
	if err := os.WriteFile(p, []byte("package a\n\nfunc f() {\n    slog.ErrorContext(ctx, \"x\", \"err\", err)\n}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := lineSnippet(p, 4)
	if got != "slog.ErrorContext(ctx, \"x\", \"err\", err)" {
		t.Fatalf("normalized snippet = %q", got)
	}
	if lineSnippet(p, 99) != "" || lineSnippet(filepath.Join(dir, "missing.go"), 1) != "" {
		t.Fatal("out-of-range and unreadable files must yield empty snippets")
	}
}

func TestApplyBaselineDuplicateFingerprints(t *testing.T) {
	now := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	v1 := Violation{Rule: "GGO004", Severity: "error", Path: "svc.go", Line: 10, Context: "dup()"}
	v2 := Violation{Rule: "GGO004", Severity: "error", Path: "svc.go", Line: 12, Context: "dup()"}
	fp := violationFingerprint("GGO004", "svc.go", "fn", "dup()")
	exp := now.AddDate(0, 1, 0).Format(time.RFC3339)
	base := Baseline{Entries: []BaselineEntry{
		{Rule: "GGO004", File: "svc.go", Owner: "team", Reason: "one", ExpiresAt: exp, Fingerprint: fp},
		{Rule: "GGO004", File: "svc.go", Owner: "team", Reason: "two", ExpiresAt: exp, Fingerprint: fp},
	}}
	enc := map[string]string{"svc.go:10": "fn", "svc.go:12": "fn"}
	res, err := applyBaseline([]Violation{v1, v2}, base, enc, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.violations) != 0 || len(res.pruneHints) != 0 {
		t.Fatalf("duplicate baseline entries must both match without false prune hints: %+v", res)
	}
}
