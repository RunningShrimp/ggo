package main

import (
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/RunningShrimp/ggo/cmd/ggo/internal/contract"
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

type snapshotOp struct {
	Security []map[string][]string `json:"security"`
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
	var eps []endpoint
	for path, methods := range doc.Paths {
		for method, op := range methods {
			method = strings.ToUpper(method)
			scheme, perms, ok := contract.Security(op.Security)
			if !ok {
				return nil, nil, refuse("endpoint %s %s has missing or ambiguous security requirements", method, path)
			}
			if _, declared := doc.Components.SecuritySchemes[scheme]; scheme != "" && !declared {
				return nil, nil, refuse("endpoint %s %s references undeclared security scheme %q", method, path, scheme)
			}
			slices.Sort(perms)
			eps = append(eps, endpoint{Method: method, Path: path, Scheme: scheme, Perms: perms})
		}
	}
	slices.SortFunc(eps, func(a, b endpoint) int {
		return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Method, b.Method))
	})
	return &doc, eps, nil
}
