package main

import (
	"encoding/json"
	"fmt"
	"os"
	"time"
)

// Offline contract export inputs. Per docs/roadmap-2027.md section 7 these
// tools read only the file named on the command line, cap the snapshot at
// 8 MiB, finish within 5 seconds, and never leave a half-written artifact
// behind when a limit is exceeded.
const (
	maxSnapshotBytes = 8 << 20 // 8 MiB
	maxLLMsBytes     = 4096
	exportDeadline   = 5 * time.Second
	openAPIVersion   = "3.1.0"
)

// snapshotScheme mirrors one entry of components.securitySchemes. Only the
// identity fields are kept; free-text descriptions are dropped on purpose so
// no prose (and no leaked credential prose) can reach an artifact.
type snapshotScheme struct {
	Name string `json:"-"`
	Type string `json:"type"`
}

type snapshotOp struct {
	// Security is the operation security requirement list as written by
	// core openAPIDocument: [] for public, [{scheme: perms}] when protected.
	// Pointer form distinguishes an explicit empty list (public) from a
	// missing field (undeclared -> refused, never guessed as public).
	Security *[]map[string][]string `json:"security"`
}

type snapshotDoc struct {
	OpenAPI string `json:"openapi"`
	Info    struct {
		Title   string `json:"title"`
		Version string `json:"version"`
	} `json:"info"`
	Paths      map[string]map[string]snapshotOp `json:"paths"`
	Components struct {
		SecuritySchemes map[string]struct {
			Type string `json:"type"`
		} `json:"securitySchemes"`
	} `json:"components"`
}

// endpoint is one normalized route row shared by map and docs llms output.
type endpoint struct {
	Method string   `json:"method"`
	Path   string   `json:"path"`
	Scheme string   `json:"scheme"`
	Perms  []string `json:"perms,omitempty"`
}

type exportError struct{ msg string }

func (e *exportError) Error() string { return e.msg }

func refuse(format string, a ...any) error {
	return &exportError{msg: fmt.Sprintf(format, a...)}
}

// checkDeadline enforces the single-pass processing budget measured from the
// caller start time; exceeded budgets refuse with a contract error.
func checkDeadline(start time.Time) error {
	if time.Since(start) > exportDeadline {
		return refuse("processing exceeded the %s deadline", exportDeadline)
	}
	return nil
}

// loadSnapshot reads exactly one file from disk and validates the contract
// boundary: parseable OpenAPI 3.1.0, no undeclared scheme reference, and no
// endpoint whose protection is left undeclared.
func loadSnapshot(path string) (*snapshotDoc, []endpoint, error) {
	start := time.Now()
	st, err := os.Stat(path)
	if err != nil {
		return nil, nil, refuse("snapshot not readable: %v", err)
	}
	if st.Size() > maxSnapshotBytes {
		return nil, nil, refuse("snapshot %d bytes exceeds the %d byte limit", st.Size(), maxSnapshotBytes)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, refuse("snapshot read failed: %v", err)
	}
	var doc snapshotDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil, refuse("snapshot is not valid JSON: %v", err)
	}
	if err := checkDeadline(start); err != nil {
		return nil, nil, err
	}
	if doc.OpenAPI != openAPIVersion {
		return nil, nil, refuse("snapshot declares OpenAPI %q, only %s is supported", doc.OpenAPI, openAPIVersion)
	}
	declared := map[string]bool{}
	for name := range doc.Components.SecuritySchemes {
		declared[name] = true
	}
	var eps []endpoint
	for path, methods := range doc.Paths {
		for method, op := range methods {
			ep := endpoint{Method: upper(method), Path: path}
			if op.Security == nil {
				return nil, nil, refuse("endpoint %s %s has no security declaration; refusing to guess", upper(method), path)
			}
			switch sec := *op.Security; {
			case len(sec) == 0:
				// explicit public: no scheme, no perms
			case len(sec) == 1:
				for scheme, perms := range sec[0] {
					if !declared[scheme] {
						return nil, nil, refuse("endpoint %s %s references undeclared security scheme %q", upper(method), path, scheme)
					}
					ep.Scheme = scheme
					ep.Perms = sorted(perms)
				}
			default:
				return nil, nil, refuse("endpoint %s %s declares %d security requirements; ambiguous", upper(method), path, len(sec))
			}
			eps = append(eps, ep)
		}
	}
	sortByPath(eps)
	return &doc, eps, nil
}

func upper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 97 && c <= 122 {
			b[i] = c - 32
		}
	}
	return string(b)
}

func sorted(s []string) []string {
	out := append([]string(nil), s...)
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j] < out[j-1]; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

func sortByPath(eps []endpoint) {
	for i := 1; i < len(eps); i++ {
		for j := i; j > 0 && less(eps[j], eps[j-1]); j-- {
			eps[j], eps[j-1] = eps[j-1], eps[j]
		}
	}
}

func less(a, b endpoint) bool {
	if a.Path != b.Path {
		return a.Path < b.Path
	}
	return a.Method < b.Method
}
