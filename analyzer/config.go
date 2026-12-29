package analyzer

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// Config holds analyzer boundary settings, rule severities, and baseline location.
type Config struct {
	Version         int
	ModulesRoot     string
	PublicContracts []string
	AllowedShared   []string
	Rules           map[string]Severity
	BaselinePath    string
}

// DefaultConfig returns the default configuration for GGO001 through GGO014.
func DefaultConfig() Config {
	return Config{
		Version: 1, ModulesRoot: "internal/modules",
		PublicContracts: []string{"contract"}, AllowedShared: []string{"internal/platform", "pkg/shared"},
		Rules: map[string]Severity{
			"GGO001": SevError, "GGO002": SevError, "GGO003": SevError,
			"GGO004": SevError, "GGO005": SevError, "GGO006": SevWarn,
			"GGO007": SevWarn, "GGO008": SevError, "GGO009": SevError,
			"GGO010": SevError, "GGO011": SevWarn, "GGO012": SevWarn,
			"GGO013": SevError, "GGO014": SevWarn,
		},
		BaselinePath: ".ggo-baseline.json",
	}
}

func projectConfig(root, explicit string) (Config, string, error) {
	if explicit == "" {
		explicit = filepath.Join(findUp(root, "ggo.json"), "ggo.json")
	}
	abs, err := filepath.Abs(explicit)
	if err != nil {
		return Config{}, "", err
	}
	cfg, err := LoadConfig(abs)
	return cfg, filepath.Dir(abs), err
}

func findUp(root, name string) string {
	for dir := root; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, name)); !errors.Is(err, os.ErrNotExist) {
			return dir
		}
		if filepath.Dir(dir) == dir {
			return root
		}
	}
}

// LoadConfig reads and strictly validates a ggo.json configuration file.
func LoadConfig(path string) (Config, error) {
	cfg, p := DefaultConfig(), cmp.Or(path, "ggo.json")
	raw, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return Config{}, err
	}
	doc := struct {
		Version int `json:"version"`
		Modules struct {
			Root            *string  `json:"root"`
			PublicContracts []string `json:"public_contracts"`
			AllowedShared   []string `json:"allowed_shared"`
		} `json:"modules"`
		Rules    map[string]string `json:"rules"`
		Baseline *string           `json:"baseline"`
	}{Version: cfg.Version}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&doc); err != nil {
		return Config{}, fmt.Errorf("%s: %w", p, err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return Config{}, fmt.Errorf("%s: unexpected trailing JSON data", p)
	}
	if doc.Version <= 0 {
		return Config{}, fmt.Errorf("%s: version must be positive", p)
	}
	cfg.Version = doc.Version
	if r := doc.Modules.Root; r != nil && strings.TrimSpace(*r) == "" {
		return Config{}, fmt.Errorf("%s: modules.root: empty", p)
	} else if r != nil {
		cfg.ModulesRoot = *r
	}
	if doc.Modules.PublicContracts != nil {
		cfg.PublicContracts = doc.Modules.PublicContracts
	}
	if doc.Modules.AllowedShared != nil {
		cfg.AllowedShared = doc.Modules.AllowedShared
	}
	for k, v := range doc.Rules {
		id, _, _ := strings.Cut(k, "_")
		sev := Severity(strings.ToLower(v))
		if _, ok := cfg.Rules[id]; !ok || (sev != SevError && sev != SevWarn && sev != SevOff) {
			return Config{}, fmt.Errorf("%s: invalid rule/severity %s=%q", p, k, v)
		}
		cfg.Rules[id] = sev
	}
	if doc.Baseline != nil {
		cfg.BaselinePath = *doc.Baseline
	}
	return cfg, nil
}
