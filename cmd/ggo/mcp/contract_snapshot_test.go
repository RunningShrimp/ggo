package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

const groupFixtureRoutes = `package svc

import "x/core"

func dynamicPrefix() string { return "/dynamic" }

func reg(r *core.Router) {
	g := r.Group("/v1")
	g.Get("/users", h, core.RequirePerm("users:list", "users:read"))
	core.Raw(r, "GET", "/healthz", hh)
	g.Get[*core.Context]("/typed", h2)
	d := r.Group(dynamicPrefix())
	d.Post("/things", h3)
}
`

func TestEndpointInspectPrefixesRawAndGenerics(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "svc"), 0o755)
	os.WriteFile(filepath.Join(root, "svc", "routes.go"), []byte(groupFixtureRoutes), 0o644)
	resp := roundtrip(t, root, []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ggo_endpoint_inspect","arguments":{}}}`,
	})
	result := resp[0]["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)["text"].(string)
	for _, want := range []string{
		`"/v1/users"`,
		"RequirePerm(users:list,users:read)",
		`"/healthz"`,
		`"method": "GET"`,
		`"/v1/typed"`,
		"group prefix is dynamic",
	} {
		if !strings.Contains(content, want) {
			t.Fatalf("endpoint inspect missing %s: %s", want, content)
		}
	}
	if strings.Count(content, `"incomplete"`) != 1 {
		t.Fatalf("want exactly 1 incomplete mark, got: %s", content)
	}
}

type snapOut struct {
	Source    string `json:"source"`
	Openapi   string `json:"openapi,omitempty"`
	Stale     bool   `json:"stale"`
	Truncated bool   `json:"truncated"`
	Endpoints []struct {
		Method string   `json:"method"`
		Path   string   `json:"path"`
		Scheme string   `json:"scheme,omitempty"`
		Perms  []string `json:"perms,omitempty"`
	} `json:"endpoints"`
}

func TestContractSnapshotTool(t *testing.T) {
	root := t.TempDir()
	snap := filepath.Join(root, "snap.json")
	doc := map[string]any{
		"openapi": "3.1.0",
		"info":    map[string]any{"title": "order-example", "version": "0.1.0"},
		"paths": map[string]any{
			"/v1/orders": map[string]any{
				"post": map[string]any{
					"security":  []any{map[string]any{"demo-user": []any{"order:create"}}},
					"responses": map[string]any{"201": map[string]any{}},
				},
				"get": map[string]any{
					"security":  []any{map[string]any{"demo-user": []any{}}},
					"responses": map[string]any{"200": map[string]any{}},
				},
			},
			"/v1/orders/{id}": map[string]any{
				"get": map[string]any{
					"security":  []any{map[string]any{"demo-user": []any{}}},
					"responses": map[string]any{"200": map[string]any{}},
				},
			},
			"/healthz": map[string]any{
				"get": map[string]any{"responses": map[string]any{"200": map[string]any{}}},
			},
			"/readyz": map[string]any{
				"get": map[string]any{"responses": map[string]any{"200": map[string]any{}}},
			},
		},
	}
	b, err := json.MarshalIndent(doc, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(root, "main.go"), []byte("package main"), 0o644)
	os.WriteFile(snap, b, 0o644)
	resp := roundtrip(t, root, []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ggo_contract_snapshot","arguments":{"snapshot":"` + snap + `"}}}`,
	})
	result := resp[0]["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)["text"].(string)
	var out snapOut
	if err := json.Unmarshal([]byte(content), &out); err != nil {
		t.Fatalf("snapshot result not JSON: %v: %s", err, content)
	}
	if len(out.Endpoints) != 5 {
		t.Fatalf("want 5 endpoints, got %d: %s", len(out.Endpoints), content)
	}
	find := func(m, p string) *struct {
		Method string   `json:"method"`
		Path   string   `json:"path"`
		Scheme string   `json:"scheme,omitempty"`
		Perms  []string `json:"perms,omitempty"`
	} {
		for i := range out.Endpoints {
			if out.Endpoints[i].Method == m && out.Endpoints[i].Path == p {
				return &out.Endpoints[i]
			}
		}
		return nil
	}
	post := find("POST", "/v1/orders")
	if post == nil || post.Scheme != "demo-user" || len(post.Perms) != 1 || post.Perms[0] != "order:create" {
		t.Fatalf("POST /v1/orders parity broken: %+v", post)
	}
	lst := find("GET", "/v1/orders")
	if lst == nil || lst.Scheme != "demo-user" || len(lst.Perms) != 0 {
		t.Fatalf("GET /v1/orders parity broken: %+v", lst)
	}
	hz := find("GET", "/healthz")
	if hz == nil || hz.Scheme != "" {
		t.Fatalf("GET /healthz must stay scheme-free: %+v", hz)
	}
	if out.Stale || out.Truncated {
		t.Fatalf("fresh snapshot must not be stale or truncated: %+v", out)
	}
}

func TestContractSnapshotStale(t *testing.T) {
	root := t.TempDir()
	os.WriteFile(filepath.Join(root, "main.go"), []byte("package main"), 0o644)
	snap := filepath.Join(root, "snap.json")
	os.WriteFile(snap, []byte(`{"openapi":"3.1.0","paths":{}}`), 0o644)
	old := time.Now().Add(-time.Hour)
	os.Chtimes(snap, old, old)
	resp := roundtrip(t, root, []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ggo_contract_snapshot","arguments":{"snapshot":"` + snap + `"}}}`,
	})
	result := resp[0]["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(content, `"stale": true`) {
		t.Fatalf("snapshot older than sources must be marked stale: %s", content)
	}
}

func TestContractSnapshotIncomplete(t *testing.T) {
	root := t.TempDir()
	snap := filepath.Join(root, "snap.json")
	doc := `{"openapi":"3.1.0","paths":{
		"/public":{"get":{"security":[],"responses":{"200":{},"204":{},"400":{},"default":{}}}},
		"/missing":{"get":{}},
		"/empty":{"get":{"security":[{}]}},
		"/many":{"get":{"security":[{"a":[],"b":[]}]}},
		"/bad":{"get":{"security":[{"a":false}]}}
	}}`
	if err := os.WriteFile(snap, []byte(doc), 0o644); err != nil {
		t.Fatal(err)
	}
	raw, err := NewServer(Options{Root: root}, nil).contractSnapshot(snap)
	if err != nil {
		t.Fatal(err)
	}
	var out struct{ Endpoints []snapshotEntry }
	if err := json.Unmarshal([]byte(raw), &out); err != nil || len(out.Endpoints) != 5 {
		t.Fatalf("invalid snapshot: %v %s", err, raw)
	}
	for _, e := range out.Endpoints {
		if e.Path == "/public" {
			if e.Incomplete != "" || strings.Join(e.SuccessCodes, ",") != "200,204" {
				t.Errorf("public route: %+v", e)
			}
		} else if e.Incomplete == "" || e.Scheme != "" {
			t.Errorf("ambiguous route: %+v", e)
		}
	}
}

func TestContractSnapshotRequiresPath(t *testing.T) {
	resp := roundtrip(t, t.TempDir(), []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ggo_contract_snapshot","arguments":{}}}`,
	})
	result := resp[0]["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(content, "snapshot path is required") {
		t.Fatalf("want explicit required error: %s", content)
	}
}

func TestContractSnapshotRepoSnapshot(t *testing.T) {
	// go test child processes see a shadowed parent chain for relative paths;
	// absolute paths into the real repo work, so resolve the root from this file.
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Skip("cannot resolve repo root from source path")
	}
	repoRoot := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(file))))
	snap := filepath.Join(repoRoot, "docs", "api-freeze", "openapi-post-migration.json")
	if _, err := os.Stat(snap); err != nil {
		t.Skipf("post-migration snapshot not exported yet: %v", err)
	}
	resp := roundtrip(t, repoRoot, []string{
		fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ggo_contract_snapshot","arguments":{"snapshot":%q}}}`, snap),
	})
	result := resp[0]["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)["text"].(string)
	var out snapOut
	if err := json.Unmarshal([]byte(content), &out); err != nil {
		t.Fatalf("repo snapshot not JSON: %v", err)
	}
	if len(out.Endpoints) != 5 {
		t.Fatalf("want 5 endpoints from repo snapshot, got %d", len(out.Endpoints))
	}
	joined := content
	for _, perm := range []string{"order:create", "order:pay", "order:cancel"} {
		if !strings.Contains(joined, perm) {
			t.Fatalf("repo snapshot missing perm %s: %s", perm, content)
		}
	}
	if !strings.Contains(joined, "demo-user") {
		t.Fatalf("repo snapshot missing demo-user scheme: %s", content)
	}
}
