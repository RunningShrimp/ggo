package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/RunningShrimp/ggo/analyzer"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs(filepath.Join(wd, "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "go.work")); err != nil {
		t.Fatalf("repo root lookup: %v", err)
	}
	return root
}

func fixtureModule(t *testing.T, name string) string {
	t.Helper()
	src := filepath.Join("testdata", name)
	dst := filepath.Join(t.TempDir(), name)
	entries, err := os.ReadDir(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		t.Fatal(err)
	}
	root := repoRoot(t)
	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(src, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out := strings.ReplaceAll(string(data), "GGO_REPO_ROOT", root)
		if err := os.WriteFile(filepath.Join(dst, e.Name()), []byte(out), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dst
}

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = pw
	done := make(chan string, 1)
	go func() {
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(pr)
		done <- buf.String()
	}()
	fn()
	if err := pw.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdout = old
	return <-done
}

// TestDiagnosticContract 固化 CLI 诊断契约（P5-02）：每条违规的原因与建议
// 必须同源一致（GGO002 配 %w，GGO004 配鉴权策略建议），check 的退出码保持
// 0（合法）/1（违规）/2（用法或基础设施错误）。
func TestDiagnosticContract(t *testing.T) {
	viol := fixtureModule(t, "diag_violation")
	clean := fixtureModule(t, "diag_clean")
	t.Setenv("GOWORK", "off")

	rep, err := analyzer.Run(analyzer.Options{Root: viol, Mode: analyzer.ModeAudit, MaxItems: 50})
	if err != nil {
		t.Fatalf("audit: %v", err)
	}
	fix := map[string]string{}
	reason := map[string]string{}
	for _, v := range rep.Violations {
		fix[v.Rule] = v.SuggestedFix
		reason[v.Rule] = v.Reason
	}
	if rep.Total != 2 || len(fix) != 2 {
		t.Fatalf("want exactly GGO002+GGO004, got total=%d rules=%v", rep.Total, fix)
	}
	if !strings.Contains(reason["GGO002"], "Single Handling") || !strings.Contains(fix["GGO002"], "%w") {
		t.Fatalf("GGO002 mismatched: reason=%q fix=%q", reason["GGO002"], fix["GGO002"])
	}
	if !strings.Contains(reason["GGO004"], "auth policy") || !strings.Contains(fix["GGO004"], "RequirePerm") {
		t.Fatalf("GGO004 mismatched: reason=%q fix=%q", reason["GGO004"], fix["GGO004"])
	}

	out := captureStdout(t, func() {
		if got := run([]string{"check", "--mode=audit", "--format=json", "--root", clean}); got != 0 {
			t.Errorf("clean exit = %d, want 0", got)
		}
	})
	var cleanRep map[string]any
	if err := json.Unmarshal([]byte(out), &cleanRep); err != nil {
		t.Fatalf("decode clean report: %v output=%s", err, out)
	}
	if cleanRep["passed"] != true {
		t.Fatalf("clean report not passed: %s", out)
	}

	out = captureStdout(t, func() {
		if got := run([]string{"check", "--mode=audit", "--format=json", "--root", viol}); got != 1 {
			t.Errorf("violation exit = %d, want 1", got)
		}
	})
	var cliRep map[string]any
	if err := json.Unmarshal([]byte(out), &cliRep); err != nil {
		t.Fatalf("decode report: %v output=%s", err, out)
	}
	if cliRep["passed"] != false || cliRep["total"] != float64(2) {
		t.Fatalf("cli report: passed=%v total=%v", cliRep["passed"], cliRep["total"])
	}
	violations, ok := cliRep["violations"].([]any)
	if !ok || len(violations) != 2 {
		t.Fatalf("cli violations: %v", cliRep["violations"])
	}
	seen := map[string]string{}
	for _, item := range violations {
		m, ok := item.(map[string]any)
		if !ok {
			t.Fatalf("violation entry not object: %v", item)
		}
		rule, _ := m["rule"].(string)
		sfix, _ := m["suggested_fix"].(string)
		seen[rule] = sfix
	}
	if !strings.Contains(seen["GGO002"], "%w") || !strings.Contains(seen["GGO004"], "RequirePerm") {
		t.Fatalf("cli suggestions mismatched: %v", seen)
	}

	if got := run([]string{"check", "--mode=nope"}); got != 2 {
		t.Errorf("usage exit = %d, want 2", got)
	}
}
