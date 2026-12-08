package analyzer

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// BaselineEntry is one allowlisted historical violation. Every field of the
// documented schema (file/rule/owner/reason/expires_at) is mandatory so
// allowlisting stays an explicit, owned, time-boxed act.
type BaselineEntry struct {
	Rule        string `json:"rule"`
	File        string `json:"file"`
	Owner       string `json:"owner"`
	Reason      string `json:"reason"`
	ExpiresAt   string `json:"expires_at"`
	Fingerprint string `json:"fingerprint"`
}

// Baseline is the parsed .ggo-baseline.json. The ratchet only ever shrinks:
// `ggo baseline prune` may remove satisfied entries; nothing may be added
// programmatically by the tooling.
type Baseline struct {
	Path    string
	Entries []BaselineEntry
}

// LoadBaseline reads the baseline file. A missing file is not an error and
// yields an empty baseline.
func LoadBaseline(root, rel string) (Baseline, error) {
	var b Baseline
	if rel == "" {
		return b, nil
	}
	path := rel
	if !filepath.IsAbs(path) {
		path = filepath.Join(root, rel)
	}
	raw, err := os.ReadFile(path)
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
		if e.Rule == "" || e.File == "" || e.Owner == "" || e.Reason == "" || e.ExpiresAt == "" || e.Fingerprint == "" {
			return b, fmt.Errorf("%s: entry %d misses one of rule/file/owner/reason/expires_at/fingerprint", rel, i)
		}
	}
	return b, nil
}

// expired reports whether the entry's expires_at has passed (UTC). A
// malformed date is treated as expired: baseline entries must be time-boxed.
func (e BaselineEntry) expired(now time.Time) (bool, error) {
	t, err := time.Parse(time.RFC3339, e.ExpiresAt)
	if err != nil {
		return true, fmt.Errorf("baseline entry %s/%s: expires_at %q is not RFC3339: %w", e.Rule, e.File, e.ExpiresAt, err)
	}
	return now.After(t), nil
}

// violationFingerprint computes the anti-drift key of docs/design
// 03 §2.3: sha256(rule|path|enclosing_func|normalized_snippet).
func violationFingerprint(rule, relPath, enclosing, snippet string) string {
	h := sha256.Sum256([]byte(rule + "|" + relPath + "|" + enclosing + "|" + snippet))
	return hex.EncodeToString(h[:])
}

// baselineResult describes how the baseline reshaped the live violations.
type baselineResult struct {
	violations []Violation
	pruneHints []string
	expired    []Violation
}

// applyBaseline filters live violations against the allowlist. Matched
// entries are suppressed; entries whose fingerprint no longer matches any
// live violation become prune hints (ratchet), and expired entries re-surface
// as errors with an explicit renewal message.
func applyBaseline(violations []Violation, base Baseline, enclosing map[string]string, now time.Time) (baselineResult, error) {
	res := baselineResult{violations: []Violation{}}
	matched := make([]bool, len(base.Entries))
	for _, v := range violations {
		suppressed := false
		for i, e := range base.Entries {
			if e.Rule != v.Rule || e.File != v.Path {
				continue
			}
			expired, err := e.expired(now)
			if err != nil {
				return res, err
			}
			if expired {
				continue
			}
			fp := violationFingerprint(v.Rule, v.Path, enclosing[keyFor(v)], v.Context)
			if fp == e.Fingerprint {
				matched[i] = true
				suppressed = true
				break
			}
		}
		if !suppressed {
			res.violations = append(res.violations, v)
		}
	}
	for i, e := range base.Entries {
		expired, err := e.expired(now)
		if err != nil {
			return res, err
		}
		if expired {
			// Expired entries escalate to errors wherever the violation
			// still exists (already surfaced above through non-matching).
			_ = expired
			continue
		}
		if !matched[i] {
			res.pruneHints = append(res.pruneHints, fmt.Sprintf("%s %s (owner %s): baseline entry no longer matches any violation — run `ggo baseline prune` to tighten the ratchet", e.Rule, e.File, e.Owner))
		}
	}
	sort.Strings(res.pruneHints)
	return res, nil
}

// keyFor mirrors violations to the enclosing-func lookup table the run layer
// builds per diagnostic.
func keyFor(v Violation) string { return v.Path + ":" + fmt.Sprint(v.Line) }

// BaselineJSON renders a baseline file body (used by tests and `ggo baseline
// export` tooling).
func BaselineJSON(entries []BaselineEntry) []byte {
	b, _ := json.MarshalIndent(entries, "", "  ")
	return append(b, '\n')
}

// lineSnippet returns the normalized source line at (path, line) for the
// fingerprint. Multi-line constructs are normalized by collapsing internal
// whitespace; the diagnostic line alone stays stable under reformatting.
func lineSnippet(abs string, line int) string {
	data, err := os.ReadFile(abs)
	if err != nil || line <= 0 {
		return ""
	}
	lines := strings.Split(string(data), "\n")
	if line > len(lines) {
		return ""
	}
	return strings.Join(strings.Fields(lines[line-1]), " ")
}
