package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// writeFixtureSnapshot marshals doc and writes it under t.TempDir().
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

// orderSnapshot returns the trusted post-migration shape: five order routes, a Raw healthz route and a grouped users route.
func orderSnapshot(version string) map[string]any {
	if version == "" {
		version = "3.1.0"
	}
	sec := func(scheme string, perms ...string) []any {
		if scheme == "" && len(perms) == 0 {
			return []any{} // explicit public: empty security list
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
	if rc := run([]string{"docs", "llms", "--snapshot=" + snap, "--out=" + dirA}); rc != 0 {
		t.Fatalf("llms run1 rc=%d", rc)
	}
	if rc := run([]string{"docs", "llms", "--snapshot=" + snap, "--out=" + dirB}); rc != 0 {
		t.Fatalf("llms run2 rc=%d", rc)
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
}

func TestUnknownSchemeRefused(t *testing.T) {
	doc := orderSnapshot("")
	paths := doc["paths"].(map[string]any)
	pathOrder := paths["/v1/orders"].(map[string]any)
	ghostOp := map[string]any{
		"security": []any{map[string]any{"ghost-scheme": []any{}}},
	}
	pathOrder["patch"] = ghostOp
	snap := writeFixtureSnapshot(t, doc)
	if rc := run([]string{"map", "--snapshot=" + snap}); rc != 1 {
		t.Fatalf("map unknown-scheme rc=%d, want 1", rc)
	}
	outDir := t.TempDir()
	if rc := run([]string{"docs", "llms", "--snapshot=" + snap, "--out=" + outDir}); rc != 1 {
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
			if _, _, err := loadSnapshot(snap); err == nil {
				t.Errorf("map and docs accepted %s", op)
			}
			if _, err := contractDelta(snap, snap); !errors.Is(err, ErrInputProblem) {
				t.Errorf("delta must refuse %s, got %v", op, err)
			}
		})
	}
}

func TestOversizeLLMsRefused(t *testing.T) {
	doc := orderSnapshot("")
	paths := doc["paths"].(map[string]any)
	for i := 0; i < 400; i++ {
		name := "/v1/bulk/item-" + strconv.Itoa(i)
		paths[name] = map[string]any{"get": map[string]any{"security": []any{}}}
	}
	snap := writeFixtureSnapshot(t, doc)
	outDir := t.TempDir()
	if rc := run([]string{"docs", "llms", "--snapshot=" + snap, "--out=" + outDir}); rc != 1 {
		t.Fatalf("oversize rc=%d, want 1", rc)
	}
	if _, err := os.Stat(filepath.Join(outDir, "llms.txt")); err == nil {
		t.Fatal("oversized llms.txt was written")
	}
}

func TestSecretTermRefused(t *testing.T) {
	doc := orderSnapshot("")
	info := doc["info"].(map[string]any)
	info["title"] = "credential-store example"
	snap := writeFixtureSnapshot(t, doc)
	outDir := t.TempDir()
	if rc := run([]string{"docs", "llms", "--snapshot=" + snap, "--out=" + outDir}); rc != 1 {
		t.Fatalf("sensitive-term rc=%d, want 1", rc)
	}
	if _, err := os.Stat(filepath.Join(outDir, "llms.txt")); err == nil {
		t.Fatal("llms.txt written despite sensitive term")
	}
}

func TestOpenAPIVersionEnforced(t *testing.T) {
	snap := writeFixtureSnapshot(t, orderSnapshot("3.0.0"))
	if rc := run([]string{"map", "--snapshot=" + snap}); rc != 1 {
		t.Fatalf("old openapi rc=%d, want 1", rc)
	}
}

func TestDocsLlmsRequiresEmptyDir(t *testing.T) {
	snap := writeFixtureSnapshot(t, orderSnapshot(""))
	if rc := run([]string{"docs", "llms", "--snapshot=" + snap, "--out=" + filepath.Join(t.TempDir(), "missing")}); rc != 2 {
		t.Fatal("missing out dir must exit 2")
	}
	dirty := t.TempDir()
	if err := os.WriteFile(filepath.Join(dirty, "stale.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"docs", "llms", "--snapshot=" + snap, "--out=" + dirty}); rc != 2 {
		t.Fatal("dirty out dir must exit 2")
	}
}
