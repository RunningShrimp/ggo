package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/analyzer"
)

func TestVersionAndUsage(t *testing.T) {
	out := captureStdout(t, func() {
		if rc := run([]string{"version"}); rc != 0 {
			t.Fatalf("version rc=%d", rc)
		}
	})
	if !strings.Contains(out, "1.8.0") {
		t.Fatalf("expected version 1.8.0, got %q", out)
	}
	help := captureStdout(t, func() {
		if rc := run([]string{"help"}); rc != 0 {
			t.Fatalf("help rc=%d", rc)
		}
	})
	for _, want := range []string{
		"ggo new", "ggo gen", "ggo check", "ggo map", "ggo docs", "ggo delta", "ggo baseline", "ggo mcp",
	} {
		if !strings.Contains(help, want) {
			t.Fatalf("usage missing %q:\n%s", want, help)
		}
	}
	for _, gone := range []string{"ggo dev", "ggo sdk", "otel-weaver", "weaver-check"} {
		if strings.Contains(help, gone) {
			t.Fatalf("usage must not mention removed %q:\n%s", gone, help)
		}
	}
}

func TestNewProjectPassesBuildTestAndAudit(t *testing.T) {
	appDir := filepath.Join(t.TempDir(), "myshop")
	coreDir := filepath.Join(repoRoot(t), "core")
	t.Setenv("GOWORK", "off")

	if rc := run([]string{"new", appDir, "--module=example.com/myshop", "--core-replace=" + coreDir}); rc != 0 {
		t.Fatalf("ggo new rc=%d, want 0", rc)
	}
	for _, rel := range []string{
		"AGENTS.md",
		"ggo.json",
		"Makefile",
		"go.mod",
		"cmd/server/main.go",
		"internal/modules/order/contract/contract.go",
		"internal/modules/order/domain/order.go",
		"internal/modules/order/app/service.go",
		"internal/modules/order/adapter/sqlrepo/repo.go",
		"internal/modules/order/adapter/httpx/routes.go",
		"internal/modules/order/adapter/httpx/routes_test.go",
	} {
		if _, err := os.Stat(filepath.Join(appDir, rel)); err != nil {
			t.Fatalf("missing scaffold file %s: %v", rel, err)
		}
	}

	cmd := exec.Command("go", "test", "-race", "-count=1", "./...")
	cmd.Dir = appDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated app go test failed: %v\n%s", err, out)
	}

	auditOut := captureStdout(t, func() {
		if rc := run([]string{"check", "--mode=audit", "--format=json", "--root=" + appDir}); rc != 0 {
			t.Errorf("generated app audit rc=%d, want 0", rc)
		}
	})
	var rep analyzer.Report
	if err := json.Unmarshal([]byte(auditOut), &rep); err != nil {
		t.Fatalf("decode audit: %v\n%s", err, auditOut)
	}
	if !rep.Passed || rep.Total != 0 {
		t.Fatalf("generated app audit failed: %s", auditOut)
	}
}

func TestGenModuleBillingPassesAudit(t *testing.T) {
	appDir := filepath.Join(t.TempDir(), "shop")
	coreDir := filepath.Join(repoRoot(t), "core")
	t.Setenv("GOWORK", "off")

	if rc := run([]string{"new", appDir, "--module=example.com/shop", "--core-replace=" + coreDir}); rc != 0 {
		t.Fatalf("ggo new rc=%d", rc)
	}
	if rc := run([]string{"gen", "module", "billing", "--root=" + appDir}); rc != 0 {
		t.Fatalf("ggo gen module billing rc=%d, want 0", rc)
	}
	for _, rel := range []string{
		"internal/modules/billing/contract/contract.go",
		"internal/modules/billing/domain/billing.go",
		"internal/modules/billing/app/service.go",
		"internal/modules/billing/adapter/sqlrepo/repo.go",
		"internal/modules/billing/adapter/httpx/routes.go",
		"internal/modules/billing/adapter/httpx/routes_test.go",
	} {
		if _, err := os.Stat(filepath.Join(appDir, rel)); err != nil {
			t.Fatalf("missing generated file %s: %v", rel, err)
		}
	}

	cmd := exec.Command("go", "test", "-race", "-count=1", "./...")
	cmd.Dir = appDir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("billing module go test failed: %v\n%s", err, out)
	}

	auditOut := captureStdout(t, func() {
		if rc := run([]string{"check", "--mode=audit", "--format=json", "--root=" + appDir}); rc != 0 {
			t.Errorf("billing module audit rc=%d, want 0", rc)
		}
	})
	var rep analyzer.Report
	if err := json.Unmarshal([]byte(auditOut), &rep); err != nil {
		t.Fatalf("decode audit: %v\n%s", err, auditOut)
	}
	if !rep.Passed || rep.Total != 0 {
		t.Fatalf("billing module audit failed: %s", auditOut)
	}
}

func TestMapASTWithoutSnapshot(t *testing.T) {
	orderDir := filepath.Join(repoRoot(t), "examples")
	var rc int
	out := captureStdout(t, func() {
		rc = run([]string{"map", "--root=" + orderDir, "--module=order", "--format=json"})
	})
	if rc != 0 {
		t.Fatalf("ggo map AST rc=%d\n%s", rc, out)
	}
	var got struct {
		Count     int `json:"count"`
		Endpoints []struct {
			Method string   `json:"method"`
			Path   string   `json:"path"`
			Policy string   `json:"policy"`
			Perms  []string `json:"perms"`
		} `json:"endpoints"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("decode map AST JSON: %v\n%s", err, out)
	}
	if got.Count < 5 || len(got.Endpoints) < 5 {
		t.Fatalf("expected >=5 order endpoints from AST, got %d:\n%s", got.Count, out)
	}
	foundPost := false
	foundPay := false
	for _, ep := range got.Endpoints {
		if ep.Method == "POST" && ep.Path == "/v1/orders" {
			foundPost = true
		}
		if ep.Method == "POST" && ep.Path == "/v1/orders/{id}/pay" {
			foundPay = true
		}
	}
	if !foundPost || !foundPay {
		t.Fatalf("expected grouped /v1/orders and /v1/orders/{id}/pay, got:\n%s", out)
	}

	var rcMD int
	md := captureStdout(t, func() {
		rcMD = run([]string{"map", "--root=" + orderDir, "--module=order", "--format=md"})
	})
	if rcMD != 0 || !strings.Contains(md, "/v1/orders") || !strings.Contains(md, "|") {
		t.Fatalf("expected markdown table containing /v1/orders, rc=%d:\n%s", rcMD, md)
	}
}

func TestDocsAllowsPasswordRouteAndNonEmptyDir(t *testing.T) {
	snap := writeFixtureSnapshot(t, map[string]any{
		"openapi": "3.1.0",
		"info":    map[string]any{"title": "users-api", "version": "1.0.0"},
		"paths": map[string]any{
			"/users/password": map[string]any{
				"post": map[string]any{"security": []any{map[string]any{"bearer": []any{"users:password"}}}},
			},
			"/users/secret": map[string]any{
				"get": map[string]any{"security": []any{map[string]any{"bearer": []any{}}}},
			},
		},
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"bearer": map[string]any{"type": "http"},
			},
		},
	})
	outDir := filepath.Join(t.TempDir(), "existing-dir")
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outDir, "keep.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"docs", "--snapshot=" + snap, "--out=" + outDir}); rc != 0 {
		t.Fatalf("ggo docs rc=%d, want 0 (must allow /users/password and non-empty dir)", rc)
	}
	llms, err := os.ReadFile(filepath.Join(outDir, "llms.txt"))
	if err != nil {
		t.Fatalf("missing llms.txt: %v", err)
	}
	if !strings.Contains(string(llms), "/users/password") || !strings.Contains(string(llms), "/users/secret") {
		t.Fatalf("llms.txt missing routes:\n%s", llms)
	}
	oas, err := os.ReadFile(filepath.Join(outDir, "openapi.json"))
	if err != nil {
		t.Fatalf("missing openapi.json: %v", err)
	}
	if !json.Valid(oas) {
		t.Fatalf("openapi.json is invalid JSON")
	}
}

func TestBaselinePruneRemovesStaleEntries(t *testing.T) {
	dir := fixtureModule(t, "diag_clean")
	t.Setenv("GOWORK", "off")
	future := time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)
	entries := []analyzer.BaselineEntry{
		{
			Rule:        "GGO002",
			File:        "clean.go",
			Owner:       "team-a",
			Reason:      "legacy violation fixed",
			ExpiresAt:   future,
			Fingerprint: "deadbeef",
		},
	}
	basePath := filepath.Join(dir, ".ggo-baseline.json")
	if err := os.WriteFile(basePath, analyzer.BaselineJSON(entries), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := `{"version":1,"baseline":".ggo-baseline.json"}`
	cfgPath := filepath.Join(dir, "ggo.json")
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	out := captureStdout(t, func() {
		if rc := run([]string{"baseline", "prune", "--root=" + dir, "--config=" + cfgPath, "--format=json"}); rc != 0 {
			t.Errorf("baseline prune rc=%d, want 0", rc)
		}
	})
	var pruned struct {
		Removed int `json:"removed"`
		Kept    int `json:"kept"`
	}
	if err := json.Unmarshal([]byte(out), &pruned); err != nil {
		t.Fatalf("decode prune output: %v\n%s", err, out)
	}
	if pruned.Removed != 1 || pruned.Kept != 0 {
		t.Fatalf("expected removed=1 kept=0, got %+v", pruned)
	}
	after, err := analyzer.LoadBaseline(dir, ".ggo-baseline.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Entries) != 0 {
		t.Fatalf("expected empty baseline after prune, got %+v", after.Entries)
	}
}

func TestBaselinePruneRefusesOnCompileErrorAndHandlesSpaces(t *testing.T) {
	t.Setenv("GOWORK", "off")
	future := time.Now().Add(30 * 24 * time.Hour).UTC().Format(time.RFC3339)

	// Compile error must refuse pruning and keep baseline intact.
	broken := fixtureModule(t, "diag_clean")
	if err := os.WriteFile(filepath.Join(broken, "broken.go"), []byte("package clean\nfunc bad( {\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	entries := []analyzer.BaselineEntry{{Rule: "GGO002", File: "clean.go", Owner: "team-a", Reason: "keep", ExpiresAt: future, Fingerprint: "deadbeef"}}
	if err := os.WriteFile(filepath.Join(broken, ".ggo-baseline.json"), analyzer.BaselineJSON(entries), 0o644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(broken, "ggo.json")
	if err := os.WriteFile(cfgPath, []byte(`{"version":1,"baseline":".ggo-baseline.json"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"baseline", "prune", "--root=" + broken, "--config=" + cfgPath}); rc != 1 {
		t.Fatalf("expected rc=1 on GOCOMPILE error, got %d", rc)
	}
	kept, err := analyzer.LoadBaseline(broken, ".ggo-baseline.json")
	if err != nil || len(kept.Entries) != 1 {
		t.Fatalf("baseline must remain intact on GOCOMPILE error: err=%v entries=%+v", err, kept.Entries)
	}

	// Spaced file path must prune cleanly.
	spaced := fixtureModule(t, "diag_clean")
	spacedEntries := []analyzer.BaselineEntry{{Rule: "GGO002", File: "my file.go", Owner: "team-a", Reason: "stale", ExpiresAt: future, Fingerprint: "cafebabe"}}
	if err := os.WriteFile(filepath.Join(spaced, ".ggo-baseline.json"), analyzer.BaselineJSON(spacedEntries), 0o644); err != nil {
		t.Fatal(err)
	}
	scfg := filepath.Join(spaced, "ggo.json")
	if err := os.WriteFile(scfg, []byte(`{"version":1,"baseline":".ggo-baseline.json"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"baseline", "prune", "--root=" + spaced, "--config=" + scfg}); rc != 0 {
		t.Fatalf("expected rc=0 pruning spaced path, got %d", rc)
	}
	after, err := analyzer.LoadBaseline(spaced, ".ggo-baseline.json")
	if err != nil || len(after.Entries) != 0 {
		t.Fatalf("expected spaced path entry pruned: err=%v entries=%+v", err, after.Entries)
	}

	// Invalid format must fail with rc=2.
	if rc := run([]string{"baseline", "prune", "--root=" + spaced, "--format=xml"}); rc != 2 {
		t.Fatalf("expected rc=2 for invalid baseline format, got %d", rc)
	}

	// Prune must match by fingerprint, not just rule+file+owner.
	multi := fixtureModule(t, "diag_violation")
	var chkOut string
	var chkRC int
	chkOut = captureStdout(t, func() { chkRC = run([]string{"check", "--mode=audit", "--format=json", "--root=" + multi}) })
	if chkRC != 1 {
		t.Fatalf("expected violation rc=1, got %d: %s", chkRC, chkOut)
	}
	var rep analyzer.Report
	if err := json.Unmarshal([]byte(chkOut), &rep); err != nil || len(rep.Violations) == 0 {
		t.Fatalf("decode check: %v %s", err, chkOut)
	}
	v := rep.Violations[0]
	pair := []analyzer.BaselineEntry{
		{Rule: v.Rule, File: v.Path, Owner: "team-a", Reason: "stale-only", ExpiresAt: future, Fingerprint: "0000000000000000000000000000000000000000000000000000000000000000"},
		{Rule: v.Rule, File: v.Path, Owner: "team-a", Reason: "same-owner-second-stale", ExpiresAt: future, Fingerprint: "1111111111111111111111111111111111111111111111111111111111111111"},
	}
	if err := os.WriteFile(filepath.Join(multi, ".ggo-baseline.json"), analyzer.BaselineJSON(pair), 0o644); err != nil {
		t.Fatal(err)
	}
	mcfg := filepath.Join(multi, "ggo.json")
	if err := os.WriteFile(mcfg, []byte(`{"version":1,"baseline":".ggo-baseline.json"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"baseline", "prune", "--root=" + multi}); rc != 0 {
		t.Fatalf("baseline prune multi rc=%d", rc)
	}
	if rem, err := analyzer.LoadBaseline(multi, ".ggo-baseline.json"); err != nil || len(rem.Entries) != 0 {
		t.Fatalf("expected both stale fingerprints pruned: %v %+v", err, rem.Entries)
	}
}

func TestNewAndGenInputGuards(t *testing.T) {
	base := t.TempDir()
	for _, bad := range []string{filepath.Join(base, `bad"name`), filepath.Join(base, "bad name"), "."} {
		if rc := run([]string{"new", bad}); rc != 2 {
			t.Fatalf("ggo new %q rc=%d, want 2", bad, rc)
		}
	}
	if rc := run([]string{"new", filepath.Join(base, "valid"), "extra"}); rc != 2 {
		t.Fatalf("ggo new with extra arg rc=%d, want 2", rc)
	}
	appDir := filepath.Join(base, "shop")
	if rc := run([]string{"new", appDir, "--module=example.com/shop"}); rc != 0 {
		t.Fatalf("ggo new valid app rc=%d", rc)
	}
	if rc := run([]string{"gen", "module", "billing", "--root=" + appDir}); rc != 0 {
		t.Fatalf("first ggo gen module billing rc=%d", rc)
	}
	if rc := run([]string{"gen", "module", "billing", "--root=" + appDir}); rc != 2 {
		t.Fatalf("duplicate ggo gen module billing must refuse overwrite (rc=2), got %d", rc)
	}
	if rc := run([]string{"gen", "module", "orders", "--root=" + appDir, "extra"}); rc != 2 {
		t.Fatalf("ggo gen module with extra arg rc=%d, want 2", rc)
	}
	for _, badMod := range []string{"../evil", "BAD/Mod", "example.com/has space", "example.com/a\nb"} {
		if rc := run([]string{"new", filepath.Join(base, "badmod"), "--module=" + badMod}); rc != 2 {
			t.Fatalf("ggo new accepted invalid module %q (rc=%d)", badMod, rc)
		}
	}
	for _, badRep := range []string{"/tmp/core\nreplace foo => bar", "/tmp/core\r\n", "/tmp/core\x00"} {
		if rc := run([]string{"new", filepath.Join(base, "badrep"), "--core-replace=" + badRep}); rc != 2 {
			t.Fatalf("ggo new accepted control char in --core-replace %q (rc=%d)", badRep, rc)
		}
	}
	outside := t.TempDir()
	escapeRoot := filepath.Join(base, "esc")
	if err := os.MkdirAll(escapeRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(escapeRoot, "internal")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(escapeRoot, "go.mod"), []byte("module example.com/esc\n\ngo 1.26.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"gen", "module", "billing", "--root=" + escapeRoot}); rc != 2 {
		t.Fatalf("ggo gen module followed symlink escape (rc=%d)", rc)
	}
	if ents, err := os.ReadDir(outside); err != nil || len(ents) != 0 {
		t.Fatalf("symlink escape wrote outside root: %v %v", ents, err)
	}
	// Baseline traversal and symlink targets must be rejected.
	travDir := fixtureModule(t, "diag_clean")
	t.Setenv("GOWORK", "off")
	travCfg := filepath.Join(travDir, "ggo.json")
	if err := os.WriteFile(travCfg, []byte(`{"version":1,"baseline":"../escape.json"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"baseline", "prune", "--root=" + travDir, "--config=" + travCfg}); rc != 2 {
		t.Fatalf("baseline traversal rc=%d, want 2", rc)
	}
	symBase := filepath.Join(travDir, "sym-base.json")
	if err := os.Symlink(filepath.Join(outside, "target.json"), symBase); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(travCfg, []byte(`{"version":1,"baseline":"sym-base.json"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"baseline", "prune", "--root=" + travDir, "--config=" + travCfg}); rc != 2 {
		t.Fatalf("baseline symlink rc=%d, want 2", rc)
	}
}
