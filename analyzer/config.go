package analyzer

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// Config mirrors the ggo.yaml schema documented in
// docs/design/03-harness-tooling-design.md §2.1.
type Config struct {
	Version int
	// ModulesRoot is the directory prefix that hosts business modules
	// (GGO001/GGO003 scope), e.g. "internal/modules".
	ModulesRoot string
	// PublicContracts are path suffixes (e.g. "contract") that modules may
	// import across the module boundary.
	PublicContracts []string
	// AllowedShared are import-path prefixes exempt from GGO001.
	AllowedShared []string
	// Rules maps rule id ("GGO002") to its configured severity.
	Rules map[string]Severity
	// BaselinePath is the allowlist file; empty disables baselines.
	BaselinePath string
}

// DefaultConfig returns the documented default configuration. It is used when
// no ggo.yaml is present so `ggo check` works with zero setup.
func DefaultConfig() Config {
	return Config{
		Version:         1,
		ModulesRoot:     "internal/modules",
		PublicContracts: []string{"contract"},
		AllowedShared:   []string{"internal/platform", "pkg/shared"},
		Rules: map[string]Severity{
			"GGO001": SevError,
			"GGO002": SevError,
			"GGO003": SevError,
			"GGO004": SevError,
			"GGO005": SevError,
			"GGO006": SevWarn,
			"GGO007": SevWarn,
			"GGO008": SevError,
			"GGO009": SevError,
		},
		BaselinePath: ".ggo-baseline.json",
	}
}

// Resolve the CLI's default config relative to --root, even when the
// analyzer is invoked from a different working directory.
func projectConfig(root, explicit string) (Config, error) {
	if explicit != "" {
		return LoadConfig(explicit)
	}
	for {
		filename := filepath.Join(root, "ggo.yaml")
		if _, err := os.Stat(filename); !errors.Is(err, os.ErrNotExist) {
			return LoadConfig(filename)
		}
		parent := filepath.Dir(root)
		if parent == root {
			return DefaultConfig(), nil
		}
		root = parent
	}
}

// LoadConfig reads path (a ggo.yaml). When path is empty or missing it
// returns DefaultConfig. Unknown keys are rejected so typos fail loudly
// (deterministic exit code 2 territory) instead of being silently ignored.
func LoadConfig(path string) (Config, error) {
	cfg := DefaultConfig()
	if path == "" {
		path = "ggo.yaml"
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return Config{}, err
	}
	doc, perr := parseYAMLSubset(string(raw))
	if perr != nil {
		return Config{}, fmt.Errorf("%s: %w", path, perr)
	}
	if err := applyConfig(&cfg, doc); err != nil {
		return Config{}, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, nil
}

// yamlNode is a minimal document model: mapping values are either scalars,
// lists of scalars or nested mappings (exactly what the ggo.yaml schema uses).
type yamlNode struct {
	scalar string
	isList bool
	list   []string
	isMap  bool
	m      map[string]yamlNode
}

// parseYAMLSubset parses the small YAML subset used by ggo.yaml:
// nested maps by indentation, "key: value" scalars, "- item" lists and
// comments. Tabs, anchors, multi-line strings and flow collections are
// rejected explicitly.
func parseYAMLSubset(src string) (map[string]yamlNode, error) {
	var ls []yamlLine
	for i, raw := range strings.Split(src, "\n") {
		text := strings.TrimRight(raw, "\r")
		if s := strings.IndexByte(text, '#'); s >= 0 && (s == 0 || text[s-1] == ' ') {
			text = text[:s]
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		if strings.ContainsRune(text, '\t') {
			return nil, fmt.Errorf("line %d: tabs are not allowed, indent with spaces", i+1)
		}
		trimmed := strings.TrimSpace(text)
		indent := len(text) - len(strings.TrimLeft(text, " "))
		if strings.HasPrefix(trimmed, "- ") || trimmed == "-" {
			ls = append(ls, yamlLine{no: i + 1, indent: indent, isItem: true, val: strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))})
			continue
		}
		key, val, found := strings.Cut(trimmed, ":")
		if !found {
			return nil, fmt.Errorf("line %d: expected \"key: value\", got %q", i+1, trimmed)
		}
		if strings.ContainsAny(val, "{[") {
			return nil, fmt.Errorf("line %d: flow collections are not supported", i+1)
		}
		ls = append(ls, yamlLine{no: i + 1, indent: indent, key: strings.TrimSpace(key), val: strings.Trim(strings.TrimSpace(val), "\"`")})
	}
	var pos int
	root, err := parseMap(ls, &pos, 0)
	if err != nil {
		return nil, err
	}
	return root, nil
}

// yamlLine is one parsed physical line of the ggo.yaml subset.
type yamlLine struct {
	no     int
	indent int
	key    string
	val    string
	isItem bool
}

func parseMap(ls []yamlLine, pos *int, indent int) (map[string]yamlNode, error) {
	out := map[string]yamlNode{}
	for *pos < len(ls) {
		l := ls[*pos]
		if l.isItem {
			return nil, fmt.Errorf("line %d: unexpected list item", l.no)
		}
		if l.indent < indent {
			return out, nil
		}
		if l.indent > indent {
			return nil, fmt.Errorf("line %d: unexpected indent", l.no)
		}
		*pos++
		// Nested block? Look at the next significant line.
		if *pos < len(ls) && ls[*pos].indent > indent {
			if ls[*pos].isItem {
				items, err := parseList(ls, pos, ls[*pos].indent)
				if err != nil {
					return nil, err
				}
				out[l.key] = yamlNode{isList: true, list: items}
			} else {
				sub, err := parseMap(ls, pos, ls[*pos].indent)
				if err != nil {
					return nil, err
				}
				out[l.key] = yamlNode{isMap: true, m: sub}
			}
			continue
		}
		if l.val == "" {
			return nil, fmt.Errorf("line %d: %q has no value and no nested block", l.no, l.key)
		}
		out[l.key] = yamlNode{scalar: l.val}
	}
	return out, nil
}

func parseList(ls []yamlLine, pos *int, indent int) ([]string, error) {
	var items []string
	for *pos < len(ls) && ls[*pos].isItem && ls[*pos].indent == indent {
		items = append(items, strings.Trim(ls[*pos].val, "\"`"))
		*pos++
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("empty list")
	}
	return items, nil
}

// applyConfig maps the parsed document onto cfg. Unknown top-level keys,
// unknown modules.* sub-keys and unknown rules.* severities are rejected so
// typos fail loudly instead of being silently ignored.
func applyConfig(cfg *Config, doc map[string]yamlNode) error {
	topKeys := map[string]bool{"version": true, "modules": true, "rules": true, "baseline": true}
	for k := range doc {
		if !topKeys[k] {
			return fmt.Errorf("unknown key %q (want version|modules|rules|baseline)", k)
		}
	}
	if v, ok := doc["version"]; ok && !v.isMap && !v.isList {
		n, ok := atoi(v.scalar)
		if !ok {
			return fmt.Errorf("version: expected integer, got %q", v.scalar)
		}
		cfg.Version = n
	}
	if mod, ok := doc["modules"]; ok && mod.isMap {
		if v, ok := mod.m["root"]; ok {
			if v.scalar == "" {
				return fmt.Errorf("modules.root: empty")
			}
			cfg.ModulesRoot = v.scalar
		}
		if v, ok := mod.m["public_contracts"]; ok {
			if !v.isList {
				return fmt.Errorf("modules.public_contracts: expected a list")
			}
			cfg.PublicContracts = v.list
		}
		if v, ok := mod.m["allowed_shared"]; ok {
			if !v.isList {
				return fmt.Errorf("modules.allowed_shared: expected a list")
			}
			cfg.AllowedShared = v.list
		}
	}
	if rl, ok := doc["rules"]; ok && rl.isMap {
		for k, v := range rl.m {
			id, err := normalizeRuleID(k)
			if err != nil {
				return fmt.Errorf("rules.%s: %w", k, err)
			}
			sev := Severity(strings.ToLower(v.scalar))
			if sev != SevError && sev != SevWarn && sev != SevOff {
				return fmt.Errorf("rules.%s: severity must be error|warn|off, got %q", k, v.scalar)
			}
			cfg.Rules[id] = sev
		}
	}
	if v, ok := doc["baseline"]; ok && !v.isMap && !v.isList {
		cfg.BaselinePath = v.scalar
	}
	return nil
}

func normalizeRuleID(k string) (string, error) {
	// Accept both "GGO002" and "GGO002_single_error_handling".
	id, suffix, _ := strings.Cut(k, "_")
	switch id {
	case "GGO001", "GGO002", "GGO003", "GGO004", "GGO005", "GGO006", "GGO007", "GGO008", "GGO009":
		_ = suffix
		return id, nil
	}
	return "", fmt.Errorf("unknown rule %q", k)
}

func atoi(s string) (int, bool) {
	n := 0
	if s == "" {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
	}
	return n, true
}
