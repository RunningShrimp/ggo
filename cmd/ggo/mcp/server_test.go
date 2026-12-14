package mcp

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// roundtrip 依次发请求并收集响应。
func roundtrip(t *testing.T, root string, reqs []string) []map[string]any {
	t.Helper()
	var buf bytes.Buffer
	srv := NewServer(Options{Root: root, MaxChars: 4000, TestTimeout: 120}, &buf)
	in := strings.Join(reqs, "\n") + "\n"
	if err := srv.Serve(strings.NewReader(in)); err != nil {
		t.Fatalf("serve: %v", err)
	}
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("bad response line %q: %v", line, err)
		}
		out = append(out, m)
	}
	return out
}

func TestInitializeHandshake(t *testing.T) {
	resp := roundtrip(t, ".", []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
	})
	if len(resp) != 1 {
		t.Fatalf("want exactly 1 response (notification silent), got %d", len(resp))
	}
	result, _ := resp[0]["result"].(map[string]any)
	if result == nil || result["protocolVersion"] != "2024-11-05" {
		t.Fatalf("bad initialize result: %v", resp[0])
	}
}

func TestToolsListDeterministic(t *testing.T) {
	a := roundtrip(t, ".", []string{`{"jsonrpc":"2.0","id":1,"method":"tools/list"}`})
	b := roundtrip(t, ".", []string{`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`})
	aj, _ := json.Marshal(a[0]["result"])
	bj, _ := json.Marshal(b[0]["result"])
	if string(aj) != string(bj) {
		t.Fatal("tools/list must be deterministic")
	}
	result := a[0]["result"].(map[string]any)
	tools := result["tools"].([]any)
	if len(tools) != 5 {
		t.Fatalf("want 5 tools, got %d", len(tools))
	}
	names := map[string]bool{}
	for _, tl := range tools {
		names[tl.(map[string]any)["name"].(string)] = true
	}
	for _, want := range []string{"ggo_project_map", "ggo_endpoint_inspect", "ggo_check_diff", "ggo_run_behavior_test", "ggo_contract_snapshot"} {
		if !names[want] {
			t.Fatalf("missing tool %s", want)
		}
	}
}

func TestProjectMapTool(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "core"), 0o755)
	os.WriteFile(filepath.Join(root, "go.mod"), []byte("module x\n"), 0o644)
	os.WriteFile(filepath.Join(root, "core", "a.go"), []byte("package core\n"), 0o644)
	resp := roundtrip(t, root, []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ggo_project_map","arguments":{"depth":2}}}`,
	})
	result := resp[0]["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(content, `"name": "core"`) || !strings.Contains(content, "go.mod") {
		t.Fatalf("project map missing entries: %s", content)
	}
}

func TestEndpointInspectTool(t *testing.T) {
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "svc"), 0o755)
	os.WriteFile(filepath.Join(root, "svc", "routes.go"), []byte(
		"package svc\nimport \"x/core\"\nfunc reg(r *core.Router){ r.Get(\"/users\", h, core.RequireAuth()) }\n"), 0o644)
	resp := roundtrip(t, root, []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ggo_endpoint_inspect","arguments":{"filter":"users"}}}`,
	})
	result := resp[0]["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(content, `"/users"`) {
		t.Fatalf("endpoint scan missed /users: %s", content)
	}
}

func TestCheckDiffTool(t *testing.T) {
	resp := roundtrip(t, "..", []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ggo_check_diff","arguments":{"mode":"diff","base":"HEAD"}}}`,
	})
	result := resp[0]["result"].(map[string]any)
	content := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(content, `"tool"`) {
		t.Fatalf("check diff did not return report JSON: %s", content)
	}
}

func TestUnknownToolAndMethod(t *testing.T) {
	resp := roundtrip(t, ".", []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"nope"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"bogus/method"}`,
	})
	if resp[0]["result"] == nil || resp[0]["result"].(map[string]any)["isError"] != true {
		t.Fatalf("unknown tool should be isError result: %v", resp[0])
	}
	if resp[1]["error"] == nil || resp[1]["error"].(map[string]any)["code"].(float64) != -32601 {
		t.Fatalf("unknown method should be -32601: %v", resp[1])
	}
}

func TestRunBehaviorTestGuard(t *testing.T) {
	resp := roundtrip(t, ".", []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ggo_run_behavior_test","arguments":{"target":"../../etc"}}}`,
	})
	result := resp[0]["result"].(map[string]any)
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "module-relative") {
		t.Fatalf("path traversal must be rejected: %s", text)
	}
}

func TestTruncateMarks(t *testing.T) {
	got := truncate(strings.Repeat("x", 3000), 100)
	if len(got) >= 3000 || !strings.Contains(got, "[truncated") {
		t.Fatal("truncate must cut and annotate")
	}
}
