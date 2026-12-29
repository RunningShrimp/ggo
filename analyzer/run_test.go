package analyzer

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestRunModuleBoundaries(t *testing.T) {
	t.Setenv("GOWORK", "off")
	root := t.TempDir()
	write := func(t *testing.T, name, body string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(t, "go.mod", "module example.org/shop\n\ngo 1.24\n")
	write(t, "internal/modules/order/handler/order.go", `package handler
import (
	_ "example.org/shop/internal/modules/pay/contract"
	_ "example.org/shop/internal/modules/pay/store"
)
func init() {}
`)
	write(t, "internal/modules/order/handler/order_test.go", "package handler_test\nfunc init() {}\n")
	write(t, "internal/modules/pay/contract/types.go", "package contract\n")
	write(t, "internal/modules/pay/store/store.go", "package store\n")
	write(t, "other/internal/modules/order/order.go", "package order\nfunc init() {}\n")
	write(t, "services/a/a.go", `package a
import (
	_ "example.org/shop/services/b/api"
	_ "example.org/shop/services/b/shared"
	_ "example.org/shop/services/b/sharedextra"
)
`)
	write(t, "services/a/a_test.go", "package a\nfunc init() {}\n")
	write(t, "services/b/api/types.go", "package api\n")
	write(t, "services/b/shared/shared.go", "package shared\n")
	write(t, "services/b/sharedextra/extra.go", "package sharedextra\n")

	check := func(t *testing.T, want ...string) {
		t.Helper()
		rep, err := Run(Options{Root: root, Mode: ModeAudit})
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, v := range rep.Violations {
			got = append(got, fmt.Sprintf("%s %s:%d", v.Rule, v.Path, v.Line))
		}
		if rep.Passed || !slices.Equal(got, want) {
			t.Fatalf("expected %v, got %+v", want, rep)
		}
	}
	t.Run("default", func(t *testing.T) {
		// GGO003 is repo-wide: covers prod and test packages even outside modules-root.
		check(t,
			"GGO001 internal/modules/order/handler/order.go:4",
			"GGO003 internal/modules/order/handler/order.go:6",
			"GGO003 internal/modules/order/handler/order_test.go:2",
			"GGO003 other/internal/modules/order/order.go:2",
			"GGO003 services/a/a_test.go:2")
	})
	t.Run("configured", func(t *testing.T) {
		write(t, "ggo.json", `{
  "modules": {
    "root": "services",
    "public_contracts": ["api"],
    "allowed_shared": ["services/b/shared"]
  }
}`)
		check(t,
			"GGO003 internal/modules/order/handler/order.go:6",
			"GGO003 internal/modules/order/handler/order_test.go:2",
			"GGO003 other/internal/modules/order/order.go:2",
			"GGO001 services/a/a.go:5",
			"GGO003 services/a/a_test.go:2")
	})
}

func TestRunTruncationPreservesVerdict(t *testing.T) {
	t.Setenv("GOWORK", "off")
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":   "module example.org/shop\n\ngo 1.24\n",
		"a.go":     "package shop\nfunc NewA(x int) error {return nil}\n",
		"b.go":     "package shop\nfunc run() { _ = undefinedName }\n",
		"ggo.json": `{"rules":{"GGO008":"warn"}}`,
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := Run(Options{Root: root, Mode: ModeAudit, ConfigPath: filepath.Join(root, "ggo.json"), MaxItems: 1})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Passed || !rep.Truncated || rep.Total != 2 || len(rep.Violations) != 1 || rep.Violations[0].Severity != "warn" {
		t.Fatalf("a warning must not hide a later error: %+v", rep)
	}
}

func TestRunGGO002ChecksCorePackage(t *testing.T) {
	t.Setenv("GOWORK", "off")
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module github.com/RunningShrimp/ggo/core\n\ngo 1.24\n")
	write("err.go", `package core
import (
	"context"
	"log/slog"
)
func f(ctx context.Context, err error) error {
	if err != nil {
		slog.ErrorContext(ctx, "boom", "err", err)
		return err
	}
	return nil
}
`)
	rep, err := Run(Options{Root: root, Mode: ModeAudit})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Passed || len(rep.Violations) == 0 || rep.Violations[0].Rule != "GGO002" {
		t.Fatalf("GGO002 must NOT exempt core/: got %+v", rep)
	}
}

func TestRunBaselineResolvesRelativeToConfigDir(t *testing.T) {
	t.Setenv("GOWORK", "off")
	parent := t.TempDir()
	sub := filepath.Join(parent, "sub")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "ggo.json"), []byte(`{"baseline":".ggo-baseline.json"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "go.mod"), []byte("module example.org/sub\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(sub, "legacy.go")
	if err := os.WriteFile(legacy, []byte("package sub\nfunc init() {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	entry := BaselineEntry{
		Rule:        "GGO003",
		File:        "legacy.go",
		Owner:       "owner",
		Reason:      "legacy init",
		ExpiresAt:   time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339),
		Fingerprint: violationFingerprint("GGO003", "legacy.go", "init", lineSnippet(legacy, 2)),
	}
	// Baseline sits next to ggo.json in parent, NOT inside --root (sub).
	if err := os.WriteFile(filepath.Join(parent, ".ggo-baseline.json"), BaselineJSON([]BaselineEntry{entry}), 0o644); err != nil {
		t.Fatal(err)
	}
	rep, err := Run(Options{Root: sub, Mode: ModeAudit, Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Passed || rep.Total != 0 {
		t.Fatalf("baseline next to ggo.json must be loaded relative to config dir: %+v", rep)
	}
}

func TestChangedFilesRejectsGitOptionAndHandlesUnicodePaths(t *testing.T) {
	root := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "a.go")
	runGit("commit", "-m", "init")

	pwn := filepath.Join(t.TempDir(), "pwn")
	for _, base := range []string{"--output=" + pwn, " --output=" + pwn, "-h"} {
		if _, err := ChangedFiles(root, base); err == nil {
			t.Fatalf("expected base %q to be rejected", base)
		}
		if _, err := os.Stat(pwn); !os.IsNotExist(err) {
			t.Fatalf("git option injection created %s (err=%v)", pwn, err)
		}
	}

	unicodeFile := "中文 文件.go"
	if err := os.WriteFile(filepath.Join(root, unicodeFile), []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, err := ChangedFiles(root, "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	if !changed[unicodeFile] {
		t.Fatalf("expected unicode+space path %q in %+v", unicodeFile, changed)
	}
}

func TestDiffModeNeverDropsCompileErrors(t *testing.T) {
	t.Setenv("GOWORK", "off")
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}

	write("go.mod", "module example.org/shop\n\ngo 1.24\n")
	write("broken.go", "package shop\nfunc broken() { _ = undefinedSymbol }\n")
	write("clean.go", "package shop\nfunc clean() int { return 1 }\n")
	write("internal/modules/order/legacy.go", "package order\nfunc init() {}\n")

	legacySnippet := lineSnippet(filepath.Join(root, "internal/modules/order/legacy.go"), 2)
	entry := BaselineEntry{
		Rule:        "GGO003",
		File:        "internal/modules/order/legacy.go",
		Owner:       "owner",
		Reason:      "legacy init",
		ExpiresAt:   time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339),
		Fingerprint: violationFingerprint("GGO003", "internal/modules/order/legacy.go", "init", legacySnippet),
	}
	if err := os.WriteFile(filepath.Join(root, ".ggo-baseline.json"), BaselineJSON([]BaselineEntry{entry}), 0o644); err != nil {
		t.Fatal(err)
	}

	runGit("init")
	runGit("config", "user.email", "test@example.com")
	runGit("config", "user.name", "Test")
	runGit("add", ".")
	runGit("commit", "-m", "init")

	write("clean.go", "package shop\nfunc clean() int { return 2 }\n")

	rep, err := Run(Options{Root: root, Mode: ModeDiff, DiffBase: "HEAD", Now: time.Now()})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Passed {
		t.Fatalf("diff mode must fail when an unchanged file has a compile error: %+v", rep)
	}
	foundCompile := false
	for _, v := range rep.Violations {
		if v.Rule == "GOCOMPILE" {
			foundCompile = true
			break
		}
	}
	if !foundCompile {
		t.Fatalf("expected GOCOMPILE violation in diff mode report, got %+v", rep)
	}
	if len(rep.PruneHints) != 0 {
		t.Fatalf("unchanged baseline entry must not produce prune hints in diff mode: %+v", rep.PruneHints)
	}
}

func TestRunGGO001AllowedSharedBeforeContrib(t *testing.T) {
	t.Setenv("GOWORK", "off")
	root := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.org/shop\n\ngo 1.24\n")
	write("ggo.json", `{"modules":{"allowed_shared":["example.org/shop/contrib/safe"]}}`)
	write("contrib/safe/safe.go", "package safe\n")
	write("contrib/bad/bad.go", "package bad\n")
	write("internal/modules/order/domain/d.go", `package domain
import (
	_ "example.org/shop/contrib/safe"
	_ "example.org/shop/contrib/bad"
)
`)
	rep, err := Run(Options{Root: root, Mode: ModeAudit})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Passed || len(rep.Violations) != 1 || rep.Violations[0].Line != 4 || rep.Violations[0].Rule != "GGO001" {
		t.Fatalf("expected only contrib/bad violation on line 4, got %+v", rep)
	}
}
