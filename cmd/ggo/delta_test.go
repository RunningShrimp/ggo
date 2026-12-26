package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func writeDeltaSnap(t *testing.T, dir, name, raw string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestContractDelta covers the fixed samples of the R3 section:
// caller-visible changes are classified, permission widening and
// tightening are reported separately, key order is not behaviour, and
// untrusted inputs refuse a pass verdict.
func TestContractDelta(t *testing.T) {
	list := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[{"demo-key":["orders:pay","orders:cancel"]}],"responses":{"200":{"content":{"application/json":{"schema":{"properties":{"id":{"type":"string"},"total":{"type":"integer"}},"type":"object"}}},"description":"OK"},"409":{"description":"conflict"}},"requestBody":{"content":{"application/json":{"schema":{"properties":{"sku":{"type":"string"}},"required":["sku"],"type":"object"}}},"required":true},"parameters":[{"name":"limit","in":"query","required":false}]}}}}`
	removedRoute := `{"openapi":"3.1.0","paths":{}}`
	fieldRemoved := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[{"demo-key":["orders:pay","orders:cancel"]}],"responses":{"200":{"content":{"application/json":{"schema":{"properties":{"id":{"type":"string"}},"type":"object"}}},"description":"OK"},"409":{"description":"conflict"}},"requestBody":{"content":{"application/json":{"schema":{"properties":{"sku":{"type":"string"}},"required":["sku"],"type":"object"}}},"required":true},"parameters":[{"name":"limit","in":"query","required":false}]}}}}`
	errorCodeRemoved := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[{"demo-key":["orders:pay","orders:cancel"]}],"responses":{"200":{"content":{"application/json":{"schema":{"properties":{"id":{"type":"string"},"total":{"type":"integer"}},"type":"object"}}},"description":"OK"}},"requestBody":{"content":{"application/json":{"schema":{"properties":{"sku":{"type":"string"}},"required":["sku"],"type":"object"}}},"required":true},"parameters":[{"name":"limit","in":"query","required":false}]}}}}`
	requiredAdded := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[{"demo-key":["orders:pay","orders:cancel"]}],"responses":{"200":{"content":{"application/json":{"schema":{"properties":{"id":{"type":"string"},"total":{"type":"integer"}},"type":"object"}}},"description":"OK"},"409":{"description":"conflict"}},"requestBody":{"content":{"application/json":{"schema":{"properties":{"sku":{"type":"string"},"qty":{"type":"integer"}},"required":["sku","qty"],"type":"object"}}},"required":true},"parameters":[{"name":"limit","in":"query","required":false}]}}}}`
	widened := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[{"demo-key":[]}],"responses":{"200":{"content":{"application/json":{"schema":{"properties":{"id":{"type":"string"},"total":{"type":"integer"}},"type":"object"}}},"description":"OK"},"409":{"description":"conflict"}},"requestBody":{"content":{"application/json":{"schema":{"properties":{"sku":{"type":"string"}},"required":["sku"],"type":"object"}}},"required":true},"parameters":[{"name":"limit","in":"query","required":false}]}}}}`
	tightened := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[{"demo-key":["orders:pay","orders:cancel","orders:admin"]}],"responses":{"200":{"content":{"application/json":{"schema":{"properties":{"id":{"type":"string"},"total":{"type":"integer"}},"type":"object"}}},"description":"OK"},"409":{"description":"conflict"}},"requestBody":{"content":{"application/json":{"schema":{"properties":{"sku":{"type":"string"}},"required":["sku"],"type":"object"}}},"required":true},"parameters":[{"name":"limit","in":"query","required":false}]}}}}`
	keyOrderOld := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[],"responses":{"200":{"description":"OK"}}}}}}`
	keyOrderNew := `{"paths":{"/a":{"get":{"responses":{"200":{"description":"OK"}},"security":[]}}},"openapi":"3.1.0"}`
	sameTwice := keyOrderOld
	digestOld := `{"openapi":"3.1.0","x-source-digest":"aaa111","paths":{"/a":{"get":{"security":[]}}}}`
	digestNew := `{"openapi":"3.1.0","x-source-digest":"bbb222","paths":{"/a":{"get":{"security":[]}}}}`
	emptyClaim := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[{}],"responses":{"200":{"description":"OK"}}}}}}`
	base := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[],"responses":{"200":{"description":"OK"}}}}}}`
	withInputs := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[],"responses":{"200":{"description":"OK"}},"parameters":[{"in":"query","name":"limit","required":true}],"requestBody":{"required":true,"content":{"application/json":{"schema":{"type":"object"}}}}}}}}`
	optionalInputs := strings.ReplaceAll(withInputs, `"required":true`, `"required":false`)
	cases := []struct {
		name     string
		old, new string
		wantErr  bool
		wantKind string
		wantN    int
	}{
		{name: "route removed", old: list, new: removedRoute, wantKind: DeltaRouteRemoved, wantN: 1},
		{name: "response field removed", old: list, new: fieldRemoved, wantKind: DeltaResponseFieldRemoved, wantN: 1},
		{name: "required param added", old: list, new: requiredAdded, wantKind: DeltaRequiredParamAdded, wantN: 1},
		{name: "new required body and parameter", old: base, new: withInputs, wantKind: DeltaRequiredParamAdded, wantN: 2},
		{name: "new optional body and parameter", old: base, new: optionalInputs, wantN: 0},
		{name: "existing inputs become required", old: optionalInputs, new: withInputs, wantKind: DeltaRequiredParamAdded, wantN: 2},
		{name: "error code removed", old: list, new: errorCodeRemoved, wantKind: DeltaErrorCodeRemoved, wantN: 1},
		{name: "perm widened", old: list, new: widened, wantKind: DeltaPermWidened, wantN: 1},
		{name: "perm tightened", old: list, new: tightened, wantKind: DeltaPermTightened, wantN: 1},
		{name: "key order only", old: keyOrderOld, new: keyOrderNew, wantN: 0},
		{name: "identical snapshots", old: sameTwice, new: sameTwice, wantN: 0},
		{name: "digest mismatch refused", old: digestOld, new: digestNew, wantErr: true, wantKind: DeltaInputProblem, wantN: 1},
		{name: "protected without mapping refused", old: base, new: emptyClaim, wantErr: true, wantKind: DeltaInputProblem, wantN: 1},
	}
	for _, tc := range cases {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			oldP := writeDeltaSnap(t, dir, "old.json", tc.old)
			newP := writeDeltaSnap(t, dir, "new.json", tc.new)
			findings, err := contractDelta(oldP, newP)
			if tc.wantErr {
				if !errors.Is(err, ErrInputProblem) {
					t.Fatalf("want ErrInputProblem, got %v", err)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(findings) != tc.wantN {
				t.Fatalf("want %d findings, got %d: %+v", tc.wantN, len(findings), findings)
			}
			if tc.wantKind != "" {
				if findings[0].Kind != tc.wantKind {
					t.Fatalf("want kind %s, got %s (%+v)", tc.wantKind, findings[0].Kind, findings[0])
				}
			}
		})
	}
	// Detail pointers required by the spec: the removed field name, the
	// removed error code and the exact permission names must appear.
	dir := t.TempDir()
	oldP := writeDeltaSnap(t, dir, "old.json", list)
	fieldP := writeDeltaSnap(t, dir, "f.json", fieldRemoved)
	codeP := writeDeltaSnap(t, dir, "c.json", errorCodeRemoved)
	reqP := writeDeltaSnap(t, dir, "r.json", requiredAdded)
	wideP := writeDeltaSnap(t, dir, "w.json", widened)
	tightP := writeDeltaSnap(t, dir, "t.json", tightened)
	if fs, err := contractDelta(oldP, fieldP); err != nil || !strings.Contains(fs[0].Detail, "total") {
		t.Fatalf("field detail: %v %+v", err, fs)
	}
	if fs, err := contractDelta(oldP, codeP); err != nil || !strings.Contains(fs[0].Detail, "409") {
		t.Fatalf("code detail: %v %+v", err, fs)
	}
	if fs, err := contractDelta(oldP, reqP); err != nil || !strings.Contains(fs[0].Detail, "qty") {
		t.Fatalf("required detail: %v %+v", err, fs)
	}
	if fs, err := contractDelta(oldP, wideP); err != nil || !strings.Contains(fs[0].Detail, "orders:pay") || !strings.Contains(fs[0].Detail, "orders:cancel") {
		t.Fatalf("widened detail: %v %+v", err, fs)
	}
	if fs, err := contractDelta(oldP, tightP); err != nil || !strings.Contains(fs[0].Detail, "orders:admin") || fs[0].Kind != DeltaPermTightened {
		t.Fatalf("tightened detail: %v %+v", err, fs)
	}
}

func TestContractDeltaStableOrder(t *testing.T) {
	dir := t.TempDir()
	old := writeDeltaSnap(t, dir, "old.json", `{"openapi":"3.1.0","paths":{
		"/b":{"post":{"security":[]}},
		"/a":{"put":{"security":[]},"get":{"security":[],"responses":{"422":{},"409":{}}}}
	}}`)
	newer := writeDeltaSnap(t, dir, "new.json", `{"openapi":"3.1.0","paths":{
		"/a":{"get":{"security":[]},"patch":{"security":[]}}, "/new":{"get":{"security":[]}}
	}}`)
	got, err := contractDelta(old, newer)
	if err != nil || len(got) != 4 || !strings.Contains(got[0].Detail, "409") ||
		!strings.Contains(got[1].Detail, "422") || got[2].Method != "PUT" || got[3].Path != "/b" {
		t.Fatalf("unexpected findings: %+v (%v)", got, err)
	}
}

// TestContractDeltaRepoSnapshots compares the frozen pre-migration
// snapshot against the post-migration snapshot. The pre snapshot carries
// empty security claims (protected operations with no credential
// mapping), so the engine must refuse the comparison for all five order
// endpoints - the Decision 2 documentation defect, detected.
func TestContractDeltaRepoSnapshots(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	root := filepath.Dir(filepath.Dir(filepath.Dir(thisFile)))
	pre := filepath.Join(root, "docs", "api-freeze", "openapi-pre-migration.json")
	post := filepath.Join(root, "docs", "api-freeze", "openapi-post-migration.json")
	if _, err := os.Stat(pre); err != nil {
		t.Skip("pre-migration snapshot not present")
	}
	if _, err := os.Stat(post); err != nil {
		t.Skip("post-migration snapshot not present")
	}
	findings, err := contractDelta(pre, post)
	if !errors.Is(err, ErrInputProblem) {
		t.Fatalf("want ErrInputProblem for pre-snapshot empty claims, got %v", err)
	}
	problems := 0
	for _, f := range findings {
		if f.Kind == DeltaInputProblem {
			problems++
		}
	}
	if problems < 5 {
		t.Fatalf("want at least 5 input problems (five protected endpoints without credential mapping), got %d: %+v", problems, findings)
	}
}
