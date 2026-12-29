package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/RunningShrimp/ggo/cmd/ggo/internal/contract"
)

func writeDeltaSnap(t *testing.T, dir, name, raw string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestContractDelta covers cross-version contract comparison:
// caller-visible changes are classified, permission widening and
// tightening are reported separately, key order is not behaviour,
// cross-version x-source-digest differences are allowed while identical
// digests with changed contracts are refused, and bidirectional checks
// catch new unprotected routes, nested envelope field removals, and
// ErrorSpec code removals.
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
	digestSameChangedOld := `{"openapi":"3.1.0","x-source-digest":"aaa111","paths":{"/a":{"get":{"security":[]}}}}`
	digestSameChangedNew := `{"openapi":"3.1.0","x-source-digest":"aaa111","paths":{}}`
	emptyClaim := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[{}],"responses":{"200":{"description":"OK"}}}}}}`
	base := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[],"responses":{"200":{"description":"OK"}}}}}}`
	withInputs := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[],"responses":{"200":{"description":"OK"}},"parameters":[{"in":"query","name":"limit","required":true}],"requestBody":{"required":true,"content":{"application/json":{"schema":{"type":"object"}}}}}}}}`
	optionalInputs := strings.ReplaceAll(withInputs, `"required":true`, `"required":false`)
	newUnprotected := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[],"responses":{"200":{"description":"OK"}}}},"\/new-open":{"post":{"security":[],"responses":{"200":{"description":"OK"}}}}}}`
	nestedOld := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[],"responses":{"200":{"content":{"application/json":{"schema":{"type":"object","properties":{"data":{"type":"object","properties":{"order":{"type":"object","properties":{"id":{"type":"string"},"total":{"type":"integer"}}}}}}}}}}}}}}}`
	nestedNew := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[],"responses":{"200":{"content":{"application/json":{"schema":{"type":"object","properties":{"data":{"type":"object","properties":{"order":{"type":"object","properties":{"id":{"type":"string"}}}}}}}}}}}}}}}`
	errSpecOld := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[],"responses":{"409":{"description":"conflict","x-error-codes":["ORDER_STATE_INVALID","ORDER_LOCKED"]}}}}}}`
	errSpecNew := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[],"responses":{"409":{"description":"conflict","x-error-codes":["ORDER_STATE_INVALID"]}}}}}}`
	ctOld := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[],"responses":{"200":{"content":{"application/json":{"schema":{"type":"object"}}}}}}}}}`
	ctNew := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[],"responses":{"200":{"content":{}}}}}}}`
	newUndeclOld := `{"openapi":"3.1.0","components":{"securitySchemes":{"ok":{}}},"paths":{}}`
	newUndeclNew := `{"openapi":"3.1.0","components":{"securitySchemes":{"ok":{}}},"paths":{"/b":{"get":{"security":[{"ghost":[]}]}}}}`
	reqArrOld := `{"openapi":"3.1.0","paths":{"/a":{"post":{"security":[],"requestBody":{"required":true,"content":{"application/json":{"schema":{"type":"array","items":{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}}}}}}}}}`
	reqArrNew := `{"openapi":"3.1.0","paths":{"/a":{"post":{"security":[],"requestBody":{"required":true,"content":{"application/json":{"schema":{"type":"array","items":{"type":"object","properties":{"id":{"type":"string"},"qty":{"type":"integer"}},"required":["id","qty"]}}}}}}}}}`
	respItemsOld := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[],"responses":{"200":{"content":{"application/json":{"schema":{"type":"array","items":{"type":"object","properties":{"id":{"type":"string"}}}}}}}}}}}}`
	respItemsNew := `{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[],"responses":{"200":{"content":{"application/json":{"schema":{"type":"array"}}}}}}}}}`

	cases := []struct {
		name     string
		old, new string
		wantErr  bool
		wantKind string
		wantN    int
	}{
		{name: "route removed", old: list, new: removedRoute, wantKind: contract.DeltaRouteRemoved, wantN: 1},
		{name: "response field removed", old: list, new: fieldRemoved, wantKind: contract.DeltaResponseFieldRemoved, wantN: 1},
		{name: "nested envelope field removed", old: nestedOld, new: nestedNew, wantKind: contract.DeltaResponseFieldRemoved, wantN: 1},
		{name: "required param added", old: list, new: requiredAdded, wantKind: contract.DeltaRequiredParamAdded, wantN: 1},
		{name: "new required body and parameter", old: base, new: withInputs, wantKind: contract.DeltaRequiredParamAdded, wantN: 2},
		{name: "new optional body and parameter", old: base, new: optionalInputs, wantN: 0},
		{name: "existing inputs become required", old: optionalInputs, new: withInputs, wantKind: contract.DeltaRequiredParamAdded, wantN: 2},
		{name: "error code removed", old: list, new: errorCodeRemoved, wantKind: contract.DeltaErrorCodeRemoved, wantN: 1},
		{name: "error spec business code removed", old: errSpecOld, new: errSpecNew, wantKind: contract.DeltaErrorCodeRemoved, wantN: 1},
		{name: "perm widened", old: list, new: widened, wantKind: contract.DeltaPermWidened, wantN: 1},
		{name: "perm tightened", old: list, new: tightened, wantKind: contract.DeltaPermTightened, wantN: 1},
		{name: "new unprotected route reported", old: base, new: newUnprotected, wantKind: contract.DeltaRouteAddedUnprotected, wantN: 1},
		{name: "key order only", old: keyOrderOld, new: keyOrderNew, wantN: 0},
		{name: "identical snapshots", old: sameTwice, new: sameTwice, wantN: 0},
		{name: "different digest cross-version allowed", old: digestOld, new: digestNew, wantN: 0},
		{name: "same digest with changed contract refused", old: digestSameChangedOld, new: digestSameChangedNew, wantErr: true, wantKind: contract.DeltaInputProblem, wantN: 2},
		{name: "protected without mapping refused", old: base, new: emptyClaim, wantErr: true, wantKind: contract.DeltaInputProblem, wantN: 1},
		{name: "response content-type removed", old: ctOld, new: ctNew, wantKind: contract.DeltaResponseFieldRemoved, wantN: 1},
		{name: "new route undeclared scheme refused", old: newUndeclOld, new: newUndeclNew, wantErr: true, wantKind: contract.DeltaInputProblem, wantN: 1},
		{name: "request array item required field added", old: reqArrOld, new: reqArrNew, wantKind: contract.DeltaRequiredParamAdded, wantN: 1},
		{name: "response array items dropped", old: respItemsOld, new: respItemsNew, wantKind: contract.DeltaResponseFieldRemoved, wantN: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			oldP := writeDeltaSnap(t, dir, "old.json", tc.old)
			newP := writeDeltaSnap(t, dir, "new.json", tc.new)
			findings, err := contract.Diff(oldP, newP, "")
			if tc.wantErr {
				if !errors.Is(err, contract.ErrInputProblem) {
					t.Fatalf("want ErrInputProblem, got %v", err)
				}
			} else if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(findings) != tc.wantN {
				t.Fatalf("want %d findings, got %d: %+v", tc.wantN, len(findings), findings)
			}
			if tc.wantKind != "" {
				found := false
				for _, f := range findings {
					if f.Kind == tc.wantKind {
						found = true
						break
					}
				}
				if !found {
					t.Fatalf("want kind %s in %+v", tc.wantKind, findings)
				}
			}
		})
	}
	dir := t.TempDir()
	oldP := writeDeltaSnap(t, dir, "old.json", list)
	fieldP := writeDeltaSnap(t, dir, "f.json", fieldRemoved)
	codeP := writeDeltaSnap(t, dir, "c.json", errorCodeRemoved)
	reqP := writeDeltaSnap(t, dir, "r.json", requiredAdded)
	wideP := writeDeltaSnap(t, dir, "w.json", widened)
	tightP := writeDeltaSnap(t, dir, "t.json", tightened)
	if fs, err := contract.Diff(oldP, fieldP, ""); err != nil || !strings.Contains(fs[0].Detail, "total") {
		t.Fatalf("field detail: %v %+v", err, fs)
	}
	if fs, err := contract.Diff(oldP, codeP, ""); err != nil || !strings.Contains(fs[0].Detail, "409") {
		t.Fatalf("code detail: %v %+v", err, fs)
	}
	if fs, err := contract.Diff(oldP, reqP, ""); err != nil || !strings.Contains(fs[0].Detail, "qty") {
		t.Fatalf("required detail: %v %+v", err, fs)
	}
	if fs, err := contract.Diff(oldP, wideP, ""); err != nil || !strings.Contains(fs[0].Detail, "orders:pay") || !strings.Contains(fs[0].Detail, "orders:cancel") {
		t.Fatalf("widened detail: %v %+v", err, fs)
	}
	if fs, err := contract.Diff(oldP, tightP, ""); err != nil || !strings.Contains(fs[0].Detail, "orders:admin") || fs[0].Kind != contract.DeltaPermTightened {
		t.Fatalf("tightened detail: %v %+v", err, fs)
	}
	nOld := writeDeltaSnap(t, dir, "no.json", nestedOld)
	nNew := writeDeltaSnap(t, dir, "nn.json", nestedNew)
	if fs, err := contract.Diff(nOld, nNew, ""); err != nil || !strings.Contains(fs[0].Detail, "data.order.total") {
		t.Fatalf("nested field detail: %v %+v", err, fs)
	}
	eOld := writeDeltaSnap(t, dir, "eo.json", errSpecOld)
	eNew := writeDeltaSnap(t, dir, "en.json", errSpecNew)
	if fs, err := contract.Diff(eOld, eNew, ""); err != nil || !strings.Contains(fs[0].Detail, "ORDER_LOCKED") {
		t.Fatalf("error spec code detail: %v %+v", err, fs)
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
	got, err := contract.Diff(old, newer, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 6 {
		t.Fatalf("want 6 findings (incl. 2 new unprotected routes), got %d: %+v", len(got), got)
	}
	if !strings.Contains(got[0].Detail, "409") || !strings.Contains(got[1].Detail, "422") ||
		got[2].Kind != contract.DeltaRouteAddedUnprotected || got[3].Method != "PUT" ||
		got[4].Path != "/b" || got[5].Path != "/new" {
		t.Fatalf("unexpected findings order: %+v", got)
	}
}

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
	findings, err := contract.Diff(pre, post, "")
	if !errors.Is(err, contract.ErrInputProblem) {
		t.Fatalf("want ErrInputProblem for pre-snapshot empty claims, got %v", err)
	}
	problems := 0
	for _, f := range findings {
		if f.Kind == contract.DeltaInputProblem {
			problems++
		}
	}
	if problems < 5 {
		t.Fatalf("want at least 5 input problems, got %d: %+v", problems, findings)
	}
}

func TestContractDeltaComponentRefsAndRelaxedRequestBody(t *testing.T) {
	oldDoc := `{
		"openapi": "3.1.0",
		"paths": {
			"/items": {
				"post": {
					"security": [],
					"parameters": [{"$ref": "#/components/parameters/Limit"}],
					"requestBody": {"$ref": "#/components/requestBodies/CreateItem"},
					"responses": {"200": {"$ref": "#/components/responses/ItemOK"}}
				}
			}
		},
		"components": {
			"parameters": {
				"Limit": {"name": "limit", "in": "query", "required": false, "schema": {"type": "integer"}}
			},
			"requestBodies": {
				"CreateItem": {
					"required": true,
					"content": {"application/json": {"schema": {"type": "object", "properties": {"sku": {"type": "string"}}}}}
				}
			},
			"responses": {
				"ItemOK": {"$ref": "#/components/responses/ItemOKInner"},
				"ItemOKInner": {
					"content": {
						"application/json": {
							"schema": {
								"type": "object",
								"properties": {"id": {"type": "string"}, "note": {"type": "string"}}
							}
						}
					}
				}
			}
		}
	}`
	relaxedDoc := `{
		"openapi": "3.1.0",
		"paths": {
			"/items": {
				"post": {
					"security": [],
					"parameters": [{"$ref": "#/components/parameters/Limit"}],
					"requestBody": {"$ref": "#/components/requestBodies/CreateItem"},
					"responses": {"200": {"$ref": "#/components/responses/ItemOK"}}
				}
			}
		},
		"components": {
			"parameters": {
				"Limit": {"name": "limit", "in": "query", "required": false, "schema": {"type": "integer"}}
			},
			"requestBodies": {
				"CreateItem": {
					"required": false,
					"content": {"application/json": {"schema": {"type": "object", "properties": {"sku": {"type": "string"}}}}}
				}
			},
			"responses": {
				"ItemOK": {
					"content": {
						"application/json": {
							"schema": {
								"type": "object",
								"properties": {"id": {"type": "string"}, "note": {"type": "string"}}
							}
						}
					}
				}
			}
		}
	}`
	dir := t.TempDir()
	oldP := writeDeltaSnap(t, dir, "old.json", oldDoc)
	relaxedP := writeDeltaSnap(t, dir, "relaxed.json", relaxedDoc)
	if fs, err := contract.Diff(oldP, relaxedP, ""); err != nil || len(fs) != 0 {
		t.Fatalf("requestBody.required true->false must be allowed: err=%v findings=%+v", err, fs)
	}

	breakingDoc := strings.Replace(relaxedDoc, `"required": false`, `"required": true`, 1)
	breakingDoc = strings.Replace(breakingDoc, `, "note": {"type": "string"}`, "", 1)
	breakingDoc = strings.Replace(
		breakingDoc,
		`"properties": {"sku": {"type": "string"}}`,
		`"required": ["sku", "qty"], "properties": {"sku": {"type": "string"}, "qty": {"type": "integer"}}`,
		1,
	)
	breakingP := writeDeltaSnap(t, dir, "breaking.json", breakingDoc)
	fs, err := contract.Diff(oldP, breakingP, "")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	kinds := map[string]bool{}
	for _, f := range fs {
		kinds[f.Kind] = true
	}
	if !kinds[contract.DeltaResponseFieldRemoved] || !kinds[contract.DeltaRequiredParamAdded] {
		t.Fatalf("expected breaking changes behind component $refs, got %+v", fs)
	}
}
