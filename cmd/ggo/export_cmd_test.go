package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/RunningShrimp/ggo/cmd/ggo/internal/contract"
)

func writeFixtureSnapshot(t *testing.T, doc map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	path := filepath.Join(t.TempDir(), "snap.json")
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	return path
}

func orderSnapshot(version string) map[string]any {
	if version == "" {
		version = "3.1.0"
	}
	sec := func(scheme string, perms ...string) []any {
		if scheme == "" && len(perms) == 0 {
			return []any{}
		}
		return []any{map[string]any{scheme: append([]string{}, perms...)}}
	}
	op := func(s []any) map[string]any { return map[string]any{"security": s} }
	return map[string]any{
		"openapi": version,
		"info":    map[string]any{"title": "order-example", "version": "0.1.0"},
		"paths": map[string]any{
			"/v1/orders":             map[string]any{"post": op(sec("demo-user", "order:create")), "get": op(sec("demo-user"))},
			"/v1/orders/{id}":        map[string]any{"get": op(sec("demo-user"))},
			"/v1/orders/{id}/pay":    map[string]any{"post": op(sec("demo-user", "order:pay"))},
			"/v1/orders/{id}/cancel": map[string]any{"post": op(sec("demo-user", "order:cancel"))},
			"/healthz":               map[string]any{"get": op(sec(""))},
			"/v1/users":              map[string]any{"get": op(sec("demo-user", "users:list", "users:read"))},
		},
		"components": map[string]any{
			"securitySchemes": map[string]any{
				"demo-user": map[string]any{"type": "apiKey", "in": "header", "name": "X-Demo-User"},
			},
		},
	}
}

func TestMapRoutes(t *testing.T) {
	snap := writeFixtureSnapshot(t, orderSnapshot(""))
	var rc int
	out := captureStdout(t, func() { rc = run([]string{"map", "--compact", "--format=json", "--snapshot=" + snap}) })
	if rc != 0 {
		t.Fatalf("map rc=%d", rc)
	}
	var parsed struct {
		Count     int              `json:"count"`
		Endpoints []map[string]any `json:"endpoints"`
	}
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("decode map output: %v; raw:\n%s", err, out)
	}
	if parsed.Count != 7 || len(parsed.Endpoints) != 7 {
		t.Fatalf("count=%d endpoints=%d, want 7/7", parsed.Count, len(parsed.Endpoints))
	}
	var rc2 int
	text := captureStdout(t, func() { rc2 = run([]string{"map", "--format=text", "--snapshot=" + snap}) })
	if rc2 != 0 {
		t.Fatalf("map text rc=%d", rc2)
	}
	for _, want := range []string{
		"POST /v1/orders auth: demo-user [order:create]",
		"GET /v1/orders auth: demo-user",
		"GET /healthz public",
		"GET /v1/users auth: demo-user [users:list,users:read]",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("text map missing %q in:\n%s", want, text)
		}
	}
}

func TestReproducibleExport(t *testing.T) {
	snap := writeFixtureSnapshot(t, orderSnapshot(""))
	var rc int
	first := captureStdout(t, func() { rc = run([]string{"map", "--compact", "--snapshot=" + snap}) })
	if rc != 0 {
		t.Fatalf("map run1 rc=%d", rc)
	}
	var rc2 int
	second := captureStdout(t, func() { rc2 = run([]string{"map", "--compact", "--snapshot=" + snap}) })
	if rc2 != 0 {
		t.Fatalf("map run2 rc=%d", rc2)
	}
	if first != second {
		t.Fatal("compact map output is not byte-identical across runs")
	}
	dirA := t.TempDir()
	dirB := t.TempDir()
	if rc := run([]string{"docs", "--snapshot=" + snap, "--out=" + dirA}); rc != 0 {
		t.Fatalf("docs run1 rc=%d", rc)
	}
	if rc := run([]string{"docs", "--snapshot=" + snap, "--out=" + dirB}); rc != 0 {
		t.Fatalf("docs run2 rc=%d", rc)
	}
	rawA, err := os.ReadFile(filepath.Join(dirA, "llms.txt"))
	if err != nil {
		t.Fatal(err)
	}
	rawB, err := os.ReadFile(filepath.Join(dirB, "llms.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(rawA) != string(rawB) || len(rawA) == 0 {
		t.Fatal("llms.txt output is not byte-identical (or empty)")
	}
	oasA, err := os.ReadFile(filepath.Join(dirA, "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	oasB, err := os.ReadFile(filepath.Join(dirB, "openapi.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(oasA) != string(oasB) || !json.Valid(oasA) {
		t.Fatal("openapi.json output is not byte-identical valid JSON")
	}
}

func TestUnknownSchemeRefused(t *testing.T) {
	doc := orderSnapshot("")
	paths := doc["paths"].(map[string]any)
	pathOrder := paths["/v1/orders"].(map[string]any)
	pathOrder["patch"] = map[string]any{
		"security": []any{map[string]any{"ghost-scheme": []any{}}},
	}
	snap := writeFixtureSnapshot(t, doc)
	if rc := run([]string{"map", "--snapshot=" + snap}); rc != 1 {
		t.Fatalf("map unknown-scheme rc=%d, want 1", rc)
	}
	outDir := t.TempDir()
	if rc := run([]string{"docs", "--snapshot=" + snap, "--out=" + outDir}); rc != 1 {
		t.Fatalf("docs unknown-scheme rc=%d, want 1", rc)
	}
	ents, _ := os.ReadDir(outDir)
	if len(ents) != 0 {
		t.Fatalf("refused run left %d artifacts", len(ents))
	}
}

func TestSnapshotInvalidSecurity(t *testing.T) {
	for name, op := range map[string]string{
		"null permissions": `{"security":[{"a":null}]}`,
		"missing":          `{}`,
		"null":             `{"security":null}`,
		"empty claim":      `{"security":[{}]}`,
		"multiple schemes": `{"security":[{"a":[],"b":[]}]}`,
		"alternatives":     `{"security":[{"a":[]},{"b":[]}]}`,
		"empty name":       `{"security":[{"":[]}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			raw := `{"openapi":"3.1.0","components":{"securitySchemes":{"a":{},"b":{},"":{}}},"paths":{"/a":{"get":` + op + `}}}`
			snap := writeDeltaSnap(t, t.TempDir(), "invalid.json", raw)
			if _, _, _, err := contract.Load(snap, contract.LoadOptions{RequireDeclaredSchemes: true}); err == nil {
				t.Errorf("map and docs accepted %s", op)
			}
			if _, err := contract.Diff(snap, snap, ""); !errors.Is(err, contract.ErrInputProblem) {
				t.Errorf("delta must refuse %s, got %v", op, err)
			}
		})
	}
}

func TestOversizeLLMsRefused(t *testing.T) {
	doc := orderSnapshot("")
	paths := doc["paths"].(map[string]any)
	for i := 0; i < 400; i++ {
		paths["/v1/bulk/item-"+strconv.Itoa(i)] = map[string]any{"get": map[string]any{"security": []any{}}}
	}
	snap := writeFixtureSnapshot(t, doc)
	outDir := t.TempDir()
	if rc := run([]string{"docs", "--snapshot=" + snap, "--out=" + outDir}); rc != 0 {
		t.Fatalf("layered export rc=%d, want 0", rc)
	}
	index := readAdapterFile(t, outDir, "llms.txt")
	full := readAdapterFile(t, outDir, "llms-full.txt")
	if len(index) == 0 || len(index) >= 4096 || len(full) < 4096 || strings.Contains(index, full) {
		t.Fatalf("oversized full export was not isolated: index=%d full=%d", len(index), len(full))
	}
	count := 0
	for path, ops := range paths {
		mod := strings.Split(strings.TrimPrefix(strings.TrimPrefix(path, "/v1/"), "/"), "/")[0]
		part := readAdapterFile(t, outDir, "llms/"+mod+".txt")
		for verb := range ops.(map[string]any) {
			want := strings.ToUpper(verb) + " " + path + " "
			if strings.Count(part, want) != 1 || strings.Count(full, want) != 1 {
				t.Fatalf("expected one %q in both exports", want)
			}
			count++
		}
	}
	if count != 407 {
		t.Fatalf("missing fixture routes: %d", count)
	}
}

func TestOpenAPIVersionEnforced(t *testing.T) {
	snap := writeFixtureSnapshot(t, orderSnapshot("3.0.0"))
	if rc := run([]string{"map", "--snapshot=" + snap}); rc != 1 {
		t.Fatalf("old openapi rc=%d, want 1", rc)
	}
}

func TestSnapshotSkipsPathItemMetadata(t *testing.T) {
	doc := orderSnapshot("")
	doc["paths"].(map[string]any)["/v1/orders"].(map[string]any)["summary"] = "orders"
	doc["paths"].(map[string]any)["/v1/orders"].(map[string]any)["description"] = "desc"
	doc["paths"].(map[string]any)["/v1/orders"].(map[string]any)["parameters"] = []any{}
	doc["paths"].(map[string]any)["/v1/orders"].(map[string]any)["servers"] = []any{}
	doc["paths"].(map[string]any)["/v1/orders"].(map[string]any)["$ref"] = "#/x"
	snap := writeFixtureSnapshot(t, doc)
	_, eps, _, err := contract.Load(snap, contract.LoadOptions{RequireDeclaredSchemes: true})
	if err != nil {
		t.Fatalf("expected metadata keys skipped, got err: %v", err)
	}
	if len(eps) != 7 {
		t.Fatalf("want 7 endpoints, got %d", len(eps))
	}
}
