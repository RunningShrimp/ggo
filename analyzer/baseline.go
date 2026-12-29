package analyzer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// BaselineEntry records a time-bounded suppression entry in .ggo-baseline.json.
type BaselineEntry struct {
	Rule        string `json:"rule"`
	File        string `json:"file"`
	Owner       string `json:"owner"`
	Reason      string `json:"reason"`
	ExpiresAt   string `json:"expires_at"`
	Fingerprint string `json:"fingerprint"`
}

// Baseline holds the loaded suppression entries and their source path.
type Baseline struct {
	Path    string
	Entries []BaselineEntry
}

// LoadBaseline reads and validates a baseline JSON file relative to baseDir.
func LoadBaseline(baseDir, rel string) (Baseline, error) {
	var b Baseline
	if rel == "" {
		return b, nil
	}
	p := rel
	if !filepath.IsAbs(p) {
		p = filepath.Join(baseDir, rel)
	}
	raw, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return b, err
	}
	if err := json.Unmarshal(raw, &b.Entries); err != nil {
		return b, fmt.Errorf("%s: %w", rel, err)
	}
	b.Path = rel
	for i, e := range b.Entries {
		if slices.Contains([]string{e.Rule, e.File, e.Owner, e.Reason, e.ExpiresAt, e.Fingerprint}, "") {
			return b, fmt.Errorf("%s: entry %d misses required field", rel, i)
		}
	}
	return b, nil
}

func violationFingerprint(rule, relPath, enclosing, snippet string) string {
	h := sha256.Sum256([]byte(rule + "|" + relPath + "|" + enclosing + "|" + snippet))
	return hex.EncodeToString(h[:])
}

type baselineResult struct {
	violations        []Violation
	pruneHints        []string
	staleFingerprints []string
}

func applyBaseline(
	violations []Violation,
	base Baseline,
	enclosing map[string]string,
	now time.Time,
) (baselineResult, error) {
	res := baselineResult{violations: []Violation{}}
	expired, matched := make([]bool, len(base.Entries)), make([]bool, len(base.Entries))
	for i, e := range base.Entries {
		t, err := time.Parse(time.RFC3339, e.ExpiresAt)
		if err != nil {
			return res, fmt.Errorf("baseline %s/%s: bad expires_at %q: %w", e.Rule, e.File, e.ExpiresAt, err)
		}
		expired[i] = now.After(t)
	}
	for _, v := range violations {
		suppressed := false
		for i, e := range base.Entries {
			if v.Rule == "GOCOMPILE" || expired[i] || matched[i] || e.Rule != v.Rule || e.File != v.Path {
				continue
			}
			fp := violationFingerprint(v.Rule, v.Path, enclosing[keyFor(v)], v.Context)
			if fp == e.Fingerprint {
				matched[i], suppressed = true, true
				break
			}
		}
		if !suppressed {
			res.violations = append(res.violations, v)
		}
	}
	for i, e := range base.Entries {
		if !expired[i] && !matched[i] {
			hint := fmt.Sprintf("%s %s (owner %s): stale baseline — run `ggo baseline prune`", e.Rule, e.File, e.Owner)
			res.pruneHints = append(res.pruneHints, hint)
			res.staleFingerprints = append(res.staleFingerprints, e.Fingerprint)
		}
	}
	slices.Sort(res.pruneHints)
	return res, nil
}

func keyFor(v Violation) string { return fmt.Sprintf("%s:%d", v.Path, v.Line) }

// BaselineJSON formats baseline entries as indented JSON with a trailing newline.
func BaselineJSON(entries []BaselineEntry) []byte {
	b, _ := json.MarshalIndent(entries, "", "  ")
	return append(b, '\n')
}

func lineSnippet(abs string, line int) string {
	data, err := os.ReadFile(abs)
	if lines := strings.Split(string(data), "\n"); err == nil && line > 0 && line <= len(lines) {
		return strings.Join(strings.Fields(lines[line-1]), " ")
	}
	return ""
}
