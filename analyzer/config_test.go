package analyzer

import (
	"os"
	"path/filepath"
	"testing"
)

func writeTemp(t *testing.T, name, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadConfigMissingReturnsDefaults(t *testing.T) {
	cfg, err := LoadConfig(filepath.Join(t.TempDir(), "ggo.yaml"))
	if err != nil {
		t.Fatalf("missing file must fall back to defaults: %v", err)
	}
	want := DefaultConfig()
	if cfg.ModulesRoot != want.ModulesRoot || cfg.BaselinePath != want.BaselinePath {
		t.Fatalf("defaults drifted: %+v", cfg)
	}
	if cfg.Rules["GGO002"] != SevError || cfg.Rules["GGO006"] != SevWarn ||
		cfg.Rules["GGO008"] != SevError || cfg.Rules["GGO009"] != SevError {
		t.Fatalf("default severities drifted: %+v", cfg.Rules)
	}
}

func TestLoadConfigFullDocument(t *testing.T) {
	path := writeTemp(t, "ggo.yaml", `# ggo gate configuration
version: 1

modules:
  root: svc/modules
  public_contracts:
    - contract
    - api
  allowed_shared:
    - svc/internal/platform

rules:
  GGO001: error
  GGO006_endpoint_client_timeout: off
  GGO007: warn
  GGO008: error
  GGO009_api: off

baseline: .ggo-baseline.json
`)
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.ModulesRoot != "svc/modules" {
		t.Fatalf("ModulesRoot = %q", cfg.ModulesRoot)
	}
	if len(cfg.PublicContracts) != 2 || cfg.PublicContracts[1] != "api" {
		t.Fatalf("PublicContracts = %+v", cfg.PublicContracts)
	}
	if len(cfg.AllowedShared) != 1 || cfg.AllowedShared[0] != "svc/internal/platform" {
		t.Fatalf("AllowedShared = %+v", cfg.AllowedShared)
	}
	if cfg.Rules["GGO006"] != SevOff {
		t.Fatalf("aliased rule override lost: %+v", cfg.Rules)
	}
	if cfg.Rules["GGO007"] != SevWarn {
		t.Fatalf("GGO007 severity = %q", cfg.Rules["GGO007"])
	}
	if cfg.Rules["GGO008"] != SevError || cfg.Rules["GGO009"] != SevOff {
		t.Fatalf("GGO008/GGO009 overrides lost: %+v", cfg.Rules)
	}
}

func TestLoadConfigRejections(t *testing.T) {
	cases := map[string]string{
		"unknown key": `nonsense: true`,
		"unknown rule": `rules:
  GGO999: warn`,
		"bad severity": `rules:
  GGO002: fatal`,
		"bad version": `version: v1`,
		"tabs":        "modules:\n\troot: x\n",
		"flow":        `modules: {root: x}`,
		"bare key":    `justakey`,
		"empty root": `modules:
  root:`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := LoadConfig(writeTemp(t, "ggo.yaml", body)); err == nil {
				t.Fatalf("%s must be rejected", name)
			}
		})
	}
}

func TestParseYAMLSubsetComments(t *testing.T) {
	doc, err := parseYAMLSubset("version: 1 # inline comment\nbaseline: .ggo-baseline.json\n")
	if err != nil {
		t.Fatal(err)
	}
	if doc["version"].scalar != "1" || doc["baseline"].scalar != ".ggo-baseline.json" {
		t.Fatalf("comment stripping broke scalars: %+v", doc)
	}
}
