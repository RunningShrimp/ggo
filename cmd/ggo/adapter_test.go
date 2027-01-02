package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/analyzer"
	"golang.org/x/mod/modfile"
)

func readAdapterFile(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeAdapterFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestCmdAddDryRunAndAllowlist(t *testing.T) {
	dir := t.TempDir()
	base := "module example.com/shop\n\ngo 1.26.0\n\nrequire github.com/RunningShrimp/ggo/core v1.1.7\n"
	writeAdapterFile(t, dir, "go.mod", base)
	writeAdapterFile(t, dir, "main.go", "package main\nfunc main() {}\n")
	root := "--root=" + dir
	const contrib = "github.com/RunningShrimp/ggo/contrib"
	writeAdapterFile(t, dir, "contrib/go.mod", "module "+contrib+"\n\ngo 1.26.0\n")
	workspace := "go 1.26.0\n\nuse .\n"
	writeAdapterFile(t, dir, "go.work", workspace)
	for _, name := range []string{"broker/other", "../broker/kafka", "broker/kafka\n", "--help", "/tmp", "broker/kafka@v1.2.0"} {
		if rc := run([]string{"add", name, root}); rc != 2 {
			t.Fatalf("add %q rc=%d", name, rc)
		}
	}
	valid := "transport/connect transport/grpc data/pgx obs/otel obs/prom config/yaml auth/oidc " +
		"resilience/redis nacos/config nacos/registry registry/etcd broker/nats broker/kafka"
	for _, name := range strings.Fields(valid) {
		var rc int
		out := captureStdout(t, func() { rc = run([]string{"add", name, root, "--dry-run"}) })
		if rc != 0 {
			t.Fatalf("dry-run %s rc=%d", name, rc)
		}
		wantMod := contrib
		if strings.HasPrefix(name, "obs/") {
			wantMod = contrib + "/obs"
		} else if strings.HasPrefix(name, "nacos/") {
			wantMod = contrib + "/nacos"
		}
		for _, want := range []string{
			"require " + wantMod + " v1.1.7",
			`import adapter "github.com/RunningShrimp/ggo/contrib/` + name + `"`,
			"host.WithSuite(", "adapter.With", "main.go",
		} {
			if !strings.Contains(out, want) {
				t.Fatalf("dry-run %s missing %s in %s", name, want, out)
			}
		}
	}
	removed := []string{
		"defaults", "broker/watermill", "config/koanf", "flags/openfeature", "ai", "mcp", "config/k8s",
		"openapi", "resilience/sentinel", "config/nacos", "registry/nacos",
	}
	for _, name := range removed {
		if rc := run([]string{"add", name, root, "--dry-run"}); rc != 2 {
			t.Fatalf("removed module %s should be rejected (rc=%d)", name, rc)
		}
	}
	if readAdapterFile(t, dir, "go.mod") != base || readAdapterFile(t, dir, "go.work") != workspace {
		t.Fatal("dry-run or invalid input changed files")
	}
	for range 2 {
		if rc := run([]string{"add", "broker/kafka", root}); rc != 0 {
			t.Fatal(rc)
		}
	}
	if src := readAdapterFile(t, dir, "go.mod"); strings.Count(src, contrib+" v1.1.7") != 1 || strings.Contains(src, "replace") {
		t.Fatal(src)
	}
	if src := readAdapterFile(t, dir, "go.work"); !strings.Contains(src, "./contrib") || !strings.Contains(src, contrib+" v1.1.7 => ./contrib") {
		t.Fatal(src)
	}
	if readAdapterFile(t, dir, "main.go") != "package main\nfunc main() {}\n" {
		t.Fatal("rewrote main.go")
	}
	writeAdapterFile(t, dir, "go.mod", base+"\nrequire "+contrib+" v1.9.1\n")
	if rc := run([]string{"add", "broker/kafka", root}); rc != 0 || !strings.Contains(readAdapterFile(t, dir, "go.mod"), contrib+" v1.9.1") {
		t.Fatal("downgraded existing adapter")
	}
}

func TestCmdGenAdapterPassesSpitest(t *testing.T) {
	started := time.Now()
	dir := t.TempDir()
	repo := repoRoot(t)
	for _, name := range []string{"core", "kit", "testkit"} {
		if err := os.CopyFS(filepath.Join(dir, name), os.DirFS(filepath.Join(repo, name))); err != nil {
			t.Fatal(err)
		}
	}
	kit, err := modfile.Parse("kit/go.mod", []byte(readAdapterFile(t, dir, "kit/go.mod")), nil)
	if err != nil {
		t.Fatal(err)
	}
	version := ""
	for _, r := range kit.Require {
		if r.Mod.Path == "github.com/RunningShrimp/ggo/core" {
			version = r.Mod.Version
		}
	}
	if version == "" {
		t.Fatal("missing release pin")
	}
	t.Setenv("GOWORK", "off")
	for _, tc := range []struct{ port, category, tck string }{
		{"config", "config", "TestConfigSource"}, {"registry", "registry", "TestRegistryDiscovery"},
		{"tx", "data", "TestTxManager"}, {"limiter", "resilience", "TestLimiter"},
		{"broker", "broker", "TestBroker"}, {"transport", "transport", "TestComponentLifecycle"},
	} {
		t.Run(tc.port, func(t *testing.T) {
			cmd := []string{"gen", "adapter", tc.port, "test_v2", "--root=" + dir}
			if rc := run(cmd); rc != 0 {
				t.Fatalf("%v rc=%d", cmd, rc)
			}
			rel := "contrib/" + tc.category + "/test_v2"
			target := filepath.Join(dir, rel)
			mod := readAdapterFile(t, target, "go.mod")
			if !strings.Contains(mod, "module github.com/RunningShrimp/ggo/"+rel) || strings.Contains(mod, "replace") {
				t.Fatal(mod)
			}
			if !strings.Contains(readAdapterFile(t, dir, "go.work"), "./"+rel) {
				t.Fatal("not registered by go work use")
			}
			if !strings.Contains(readAdapterFile(t, target, "spitest_test.go"), "spitest."+tc.tck+"(") {
				t.Fatal("missing matching TCK")
			}
			if src := readAdapterFile(t, target, "integration_test.go"); !strings.HasPrefix(src, "//go:build integration") || !strings.Contains(strings.ToLower(src), "podman") {
				t.Fatal(src)
			}
			src := readAdapterFile(t, target, "test_v2.go")
			for _, want := range []string{"OnStart(", "OnStop(", "Health(", "Client(", "opts ...Option"} {
				if !strings.Contains(src, want) {
					t.Fatalf("source missing %s: %s", want, src)
				}
			}
			if rc := run(cmd); rc != 2 || readAdapterFile(t, target, "test_v2.go") != src {
				t.Fatalf("overwrote adapter rc=%d", rc)
			}
			// Pin the unpublished release only in a disposable alternate modfile.
			m, err := modfile.Parse("go.mod", []byte(mod), nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range m.Require {
				if r.Mod.Version != version {
					t.Fatalf("wrong release pin %s", r.Mod)
				}
				if err := m.AddReplace(r.Mod.Path, version, filepath.Join(dir, filepath.Base(r.Mod.Path)), ""); err != nil {
					t.Fatal(err)
				}
			}
			pinned, err := m.Format()
			if err != nil {
				t.Fatal(err)
			}
			local := filepath.Join(t.TempDir(), "dev.mod")
			if err := os.WriteFile(local, pinned, 0600); err != nil {
				t.Fatal(err)
			}
			test := exec.CommandContext(t.Context(), "go", "test", "-race", "-count=1", "-mod=readonly", "-modfile="+local, "./...")
			test.Dir = target
			if out, err := test.CombinedOutput(); err != nil {
				t.Fatalf("GOWORK=off %s %v\n%s", tc.port, err, out)
			}
			t.Setenv("GOWORK", filepath.Join(dir, "go.work"))
			var rc int
			audit := captureStdout(t, func() { rc = run([]string{"check", "--mode=audit", "--format=json", "--root=" + target}) })
			var rep analyzer.Report
			if err := json.Unmarshal([]byte(audit), &rep); err != nil || rc != 0 || !rep.Passed || rep.Total != 0 {
				t.Fatalf("audit rc=%d %v\n%s", rc, err, audit)
			}
			if readAdapterFile(t, target, "go.mod") != mod {
				t.Fatal("module changed during verification")
			}
		})
	}
	if d := time.Since(started); d >= 4*time.Hour {
		t.Fatal(d)
	} else {
		t.Logf("six adapters generated, tested and audited in %s", d)
	}
}

func TestAdapterBoundaries(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	writeAdapterFile(t, root, "go.mod", "module example.com/app\n\ngo 1.26.0\n")
	for _, args := range [][]string{{"unknown", "demo"}, {"config", "../demo"}, {"tx", "demo-other"}, {"broker", "0foo"}, {"registry", "Demo"}, {"config", "-x"}, {"limiter", "x", "extra"}} {
		if rc := run(append(append([]string{"gen", "adapter"}, args...), "--root="+root)); rc != 2 {
			t.Fatalf("accepted %v", args)
		}
	}
	if err := os.Symlink(outside, filepath.Join(root, "contrib")); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"gen", "adapter", "config", "demo", "--root=" + root}); rc != 2 {
		t.Fatal("escaped root")
	}
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Fatalf("unexpected side effect %v %v", entries, err)
	}
	if err := os.Remove(filepath.Join(root, "contrib")); err != nil {
		t.Fatal(err)
	}
	writeAdapterFile(t, root, "go.work", "invalid workspace")
	if rc := run([]string{"gen", "adapter", "config", "demo", "--root=" + root}); rc != 2 {
		t.Fatal("ignored invalid workspace")
	}
	if _, err := os.Stat(filepath.Join(root, "contrib/config/demo")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("left partial adapter: %v", err)
	}
	if readAdapterFile(t, root, "go.work") != "invalid workspace" {
		t.Fatal("overwrote invalid workspace")
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	if got, err := releaseVersion(r); err != nil || got != "v"+version {
		t.Fatalf("releaseVersion fallback = (%q, %v), want v%s", got, err, version)
	}
	// When <root>/go.mod exists, gen adapter derives the module prefix from it.
	if err := os.WriteFile(filepath.Join(root, "go.work"), []byte("go 1.26.0\n\nuse .\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"gen", "adapter", "config", "custom", "--root=" + root}); rc != 0 {
		t.Fatalf("gen adapter with host go.mod rc=%d", rc)
	}
	if mod := readAdapterFile(t, root, "contrib/config/custom/go.mod"); !strings.Contains(mod, "module example.com/app/contrib/config/custom") {
		t.Fatalf("expected module prefix from go.mod, got:\n%s", mod)
	}
}

func TestCmdAddPromotesIndirectAndRollsBackOnWorkspaceError(t *testing.T) {
	dir := t.TempDir()
	const mod = "github.com/RunningShrimp/ggo/contrib"
	base := "module example.com/shop\n\ngo 1.26.0\n\nrequire " + mod + " v1.9.1 // indirect\n"
	writeAdapterFile(t, dir, "go.mod", base)
	args := []string{"add", "broker/kafka", "--root=" + dir}
	if rc := run(args); rc != 0 {
		t.Fatal(rc)
	}
	if got := readAdapterFile(t, dir, "go.mod"); !strings.Contains(got, mod+" v1.9.1") || strings.Contains(got, "// indirect") {
		t.Fatalf("expected direct dependency: %s", got)
	}
	writeAdapterFile(t, dir, "go.mod", base)
	writeAdapterFile(t, dir, "contrib/go.mod", "module "+mod+"\n\ngo 1.26.0\n")
	writeAdapterFile(t, dir, "go.work", "bad workspace")
	if rc := run(args); rc != 2 || readAdapterFile(t, dir, "go.mod") != base {
		t.Fatal("workspace error did not roll back go.mod")
	}
}

func TestCatalogMatchesEmbeddedAllowlist(t *testing.T) {
	doc, err := os.ReadFile(filepath.Join(repoRoot(t), "contrib", "CATALOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	embedded, err := scaffoldFS.ReadFile("templates/adapter/CATALOG.md")
	if err != nil {
		t.Fatal(err)
	}
	names := func(doc []byte) []string {
		var names []string
		for line := range strings.Lines(string(doc)) {
			cells := strings.Split(line, "|")
			if len(cells) < 4 {
				continue
			}
			name := strings.Trim(strings.TrimSpace(cells[1]), "\x60")
			if strings.Contains(name, "/") || name == "defaults" || name == "openapi" || name == "mcp" || name == "ai" {
				names = append(names, name)
			}
		}
		slices.Sort(names)
		return names
	}
	if got, want := names(embedded), names(doc); len(want) != 13 || !slices.Equal(got, want) {
		t.Fatalf("embedded catalog %v differs from contrib/CATALOG.md %v", got, want)
	}
}

func TestAddWiresConfigAndTransportPolicies(t *testing.T) {
	root := t.TempDir()
	writeAdapterFile(t, root, "go.mod", "module example.com/app\n\ngo 1.26.0\n")
	mods := []string{"nacos/config", "config/yaml", "auth/oidc", "transport/connect", "transport/grpc"}
	for _, name := range mods {
		t.Run(name, func(t *testing.T) {
			var rc int
			out := captureStdout(t, func() { rc = run([]string{"add", name, "--root=" + root, "--dry-run"}) })
			if rc != 0 {
				t.Fatalf("add %s: exit %d", name, rc)
			}
			require := func(want string) {
				t.Helper()
				if !strings.Contains(out, want) {
					t.Errorf("missing %q in %s", want, out)
				}
			}
			switch name {
			case "transport/connect":
				require(`adapter.WithProcedurePolicy("/pkg.Svc/Method", adapter.ProcedurePolicy{Policy: contract.PolicyRequireAuth})`)
				require("dep.Mount(srv, pattern, handler)")
			case "transport/grpc":
				require(`adapter.WithAddr("127.0.0.1:9090")`)
				require("adapter.WithVerifier(")
				require("adapter.WithMethodPolicy(fullMethod, policy)")
			case "auth/oidc":
				require("httpx.WithAuthVerifier(dep)")
			default:
				require("host.WithConfigSource(dep)")
				require("host.WithConfigHandler(applyConfig)")
				if name == "config/yaml" {
					require("NewK8sSource")
				} else {
					require("host.WithComponents(dep)")
				}
			}
		})
	}
}
