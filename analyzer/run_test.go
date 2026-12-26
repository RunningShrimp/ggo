package analyzer

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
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
		check(t,
			"GGO001 internal/modules/order/handler/order.go:4",
			"GGO003 internal/modules/order/handler/order.go:6",
			"GGO003 internal/modules/order/handler/order_test.go:2")
	})
	t.Run("configured", func(t *testing.T) {
		write(t, "ggo.yaml", `modules:
  root: services
  public_contracts:
    - "api"
  allowed_shared:
    - "services/b/shared"
`)
		check(t, "GGO001 services/a/a.go:5", "GGO003 services/a/a_test.go:2")
	})
}

func TestRunTruncationPreservesVerdict(t *testing.T) {
	t.Setenv("GOWORK", "off")
	root := t.TempDir()
	for name, body := range map[string]string{
		"go.mod":   "module example.org/shop\n\ngo 1.24\n",
		"a.go":     "package shop\nfunc NewA(x int) error {return nil}\n",
		"b.go":     "package shop\nfunc run() { _ = undefinedName }\n",
		"ggo.yaml": "rules:\n  GGO008: warn\n",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rep, err := Run(Options{Root: root, Mode: ModeAudit, ConfigPath: filepath.Join(root, "ggo.yaml"), MaxItems: 1})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Passed || !rep.Truncated || rep.Total != 2 || len(rep.Violations) != 1 || rep.Violations[0].Severity != "warn" {
		t.Fatalf("a warning must not hide a later error: %+v", rep)
	}
}
