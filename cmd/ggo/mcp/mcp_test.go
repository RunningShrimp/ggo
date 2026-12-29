package mcp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

func connect(t *testing.T, opts ...Option) *sdkmcp.ClientSession {
	t.Helper()
	srv, err := NewServer(opts...)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	t1, t2 := sdkmcp.NewInMemoryTransports()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() { _ = srv.Run(ctx, t1) }()
	client := sdkmcp.NewClient(&sdkmcp.Implementation{Name: "test-client", Version: "0.1.0"}, nil)
	sess, err := client.Connect(ctx, t2, nil)
	if err != nil {
		t.Fatalf("client.Connect: %v", err)
	}
	t.Cleanup(func() { _ = sess.Close() })
	return sess
}

func callText(t *testing.T, sess *sdkmcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	res, err := sess.CallTool(context.Background(), &sdkmcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool(%s) protocol error: %v", name, err)
	}
	if len(res.Content) == 0 {
		return "", res.IsError
	}
	tc, ok := res.Content[0].(*sdkmcp.TextContent)
	if !ok {
		t.Fatalf("CallTool(%s) unexpected content type %T", name, res.Content[0])
	}
	return tc.Text, res.IsError
}

func TestListToolsAndUnknownTool(t *testing.T) {
	sess := connect(t, WithRoot(t.TempDir()))
	res, err := sess.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	names := map[string]bool{}
	for _, tl := range res.Tools {
		names[tl.Name] = true
	}
	want := []string{
		"ggo_check", "ggo_map", "ggo_delta", "ggo_run_behavior_test", "ggo_contract_snapshot", "ggo_smoke_call",
	}
	if len(names) != len(want) {
		t.Fatalf("got %d tools %v, want %d %v", len(names), names, len(want), want)
	}
	for _, name := range want {
		if !names[name] {
			t.Fatalf("missing tool %q in %v", name, names)
		}
	}
	if names["ggo_trace_inspect"] {
		t.Fatal("ggo_trace_inspect must be removed")
	}
}

func TestCheckTool(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	modRoot := filepath.Dir(filepath.Dir(file))
	sess := connect(t, WithRoot(modRoot))
	text, isErr := callText(t, sess, "ggo_check", map[string]any{"mode": "audit"})
	if isErr {
		t.Fatalf("ggo_check returned error: %s", text)
	}
	if !json.Valid([]byte(text)) || !strings.Contains(text, `"tool"`) {
		t.Fatalf("ggo_check did not return valid report JSON: %s", text)
	}
}

func TestMapAndDeltaTools(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	repoRoot := filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(file))))
	sess := connect(t, WithRoot(filepath.Join(repoRoot, "examples")))
	text, isErr := callText(t, sess, "ggo_map", map[string]any{"module": "order"})
	if isErr {
		t.Fatalf("ggo_map error: %s", text)
	}
	if !json.Valid([]byte(text)) || !strings.Contains(text, "/v1/orders") {
		t.Fatalf("ggo_map missing /v1/orders: %s", text)
	}

	root := t.TempDir()
	oldP := filepath.Join(root, "old.json")
	newP := filepath.Join(root, "new.json")
	if err := os.WriteFile(oldP, []byte(`{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[]}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(newP, []byte(`{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[]}},"/open":{"post":{"security":[]}}}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	dsess := connect(t, WithRoot(root))
	dtext, disErr := callText(t, dsess, "ggo_delta", map[string]any{"old": "old.json", "new": "new.json"})
	if disErr {
		t.Fatalf("ggo_delta error: %s", dtext)
	}
	if !strings.Contains(dtext, "route_added_unprotected") {
		t.Fatalf("ggo_delta missed new unprotected route: %s", dtext)
	}
}

func TestRunBehaviorTestSecurityAndIsolation(t *testing.T) {
	root := t.TempDir()
	sess := connect(t, WithRoot(root), WithTestTimeout(10))
	for _, bad := range []string{"-exec=sh -c id", "-toolexec=id", "std", "all", "../x", "./../x", "./foo/../bar", "/etc", "./.../foo", "./foo...", ""} {
		t.Run("reject_"+bad, func(t *testing.T) {
			text, isErr := callText(t, sess, "ggo_run_behavior_test", map[string]any{"target": bad})
			if !isErr {
				t.Fatalf("expected target %q to return isError=true, got: %s", bad, text)
			}
		})
	}
	for _, valid := range []string{".", "./...", "./core", "./core/...", "./examples/order"} {
		if !isValidTestTarget(valid) {
			t.Fatalf("expected %q to be valid", valid)
		}
	}

	// Verify subpackage isolation (NO "--" before target) and isError: true on failure.
	modRoot := t.TempDir()
	if err := os.MkdirAll(filepath.Join(modRoot, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modRoot, "go.mod"), []byte("module example.org/t\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modRoot, "root_test.go"), []byte("package t\nimport \"testing\"\nfunc TestRoot(t *testing.T){}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(modRoot, "sub", "sub_test.go"), []byte("package sub\nimport \"testing\"\nfunc TestSub(t *testing.T){ t.Fatal(\"sub-ran\") }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOWORK", "off")
	modSess := connect(t, WithRoot(modRoot), WithTestTimeout(30))
	text, isErr := callText(t, modSess, "ggo_run_behavior_test", map[string]any{"target": "./sub"})
	if !isErr {
		t.Fatalf("failing test must return isError=true, got: %s", text)
	}
	if !json.Valid([]byte(text)) || !strings.Contains(text, "sub-ran") {
		t.Fatalf("expected valid JSON containing sub-ran, got: %s", text)
	}
	if _, err := os.Stat(filepath.Join(modRoot, ".gocache")); err == nil {
		t.Fatal("ggo_run_behavior_test must not pollute --root with .gocache")
	}

	// Verify timeout terminates process group cleanly with isError=true and timed_out=true.
	sleepRoot := t.TempDir()
	if err := os.WriteFile(filepath.Join(sleepRoot, "go.mod"), []byte("module example.org/s\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sleepRoot, "sleep_test.go"), []byte("package s\nimport (\"testing\"; \"time\")\nfunc TestSlow(t *testing.T){ time.Sleep(15*time.Second) }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sleepSess := connect(t, WithRoot(sleepRoot), WithTestTimeout(1))
	stext, sisErr := callText(t, sleepSess, "ggo_run_behavior_test", map[string]any{"target": "."})
	if !sisErr || !strings.Contains(stext, `"timed_out":true`) {
		t.Fatalf("expected timed_out=true and isError=true, got isErr=%v text=%s", sisErr, stext)
	}
}

func TestMapDirectorySymlinkEscapeBlocked(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.org/m\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret.json"), []byte(`{"openapi":"3.1.0","paths":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(root, "linkdir")); err != nil {
		t.Fatal(err)
	}
	sess := connect(t, WithRoot(root))
	text, isErr := callText(t, sess, "ggo_map", map[string]any{"snapshot": "linkdir/secret.json"})
	if !isErr {
		t.Fatalf("expected directory-symlink escape in ggo_map to be blocked, got: %s", text)
	}
}

func TestContractSnapshotRejectsFIFOWithoutHanging(t *testing.T) {
	root := t.TempDir()
	pipePath := filepath.Join(root, "pipe.json")
	if err := syscall.Mkfifo(pipePath, 0o600); err != nil {
		t.Skipf("mkfifo unavailable: %v", err)
	}
	sess := connect(t, WithRoot(root))
	done := make(chan struct{})
	var text string
	var isErr bool
	go func() {
		defer close(done)
		text, isErr = callText(t, sess, "ggo_contract_snapshot", map[string]any{"snapshot": "pipe.json"})
	}()
	select {
	case <-done:
		if !isErr {
			t.Fatalf("expected FIFO snapshot to be rejected, got: %s", text)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ggo_contract_snapshot hung on FIFO named pipe")
	}
}

func TestContractSnapshotSecurityAndTruncation(t *testing.T) {
	root := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.json")
	if err := os.WriteFile(outsideFile, []byte(`{"openapi":"3.1.0","paths":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	symlinkPath := filepath.Join(root, "escape.json")
	if err := os.Symlink(outsideFile, symlinkPath); err != nil {
		t.Fatal(err)
	}
	hugePath := filepath.Join(root, "huge.json")
	f, err := os.Create(hugePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate((8 << 20) + 1); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	if err := os.MkdirAll(filepath.Join(root, "adir"), 0o755); err != nil {
		t.Fatal(err)
	}

	sess := connect(t, WithRoot(root))
	for _, tc := range []struct{ name, path string }{
		{"etc_hosts", "/etc/hosts"},
		{"traversal", "../../secret.json"},
		{"abs_outside", outsideFile},
		{"symlink_abs", symlinkPath},
		{"symlink_rel", "escape.json"},
		{"oversized_rel", "huge.json"},
		{"dir_not_regular", "adir"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, isErr := callText(t, sess, "ggo_contract_snapshot", map[string]any{"snapshot": tc.path})
			if !isErr {
				t.Fatalf("expected rejection for %q, got: %s", tc.path, text)
			}
		})
	}

	// Structured JSON truncation (never byte-sliced!) + stale detection.
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	paths := map[string]any{}
	for i := 0; i < 60; i++ {
		paths["/v1/items/resource-"+strconv.Itoa(i)] = map[string]any{"get": map[string]any{"security": []any{}}}
	}
	snapBytes, _ := json.Marshal(map[string]any{"openapi": "3.1.0", "paths": paths})
	snapPath := filepath.Join(root, "big.json")
	if err := os.WriteFile(snapPath, snapBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	_ = os.Chtimes(snapPath, old, old)

	smallSess := connect(t, WithRoot(root), WithMaxChars(500))
	text, isErr := callText(t, smallSess, "ggo_contract_snapshot", map[string]any{"snapshot": snapPath})
	if isErr {
		t.Fatalf("snapshot failed: %s", text)
	}
	var out snapshotOut
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("truncated output MUST remain valid JSON: %v\nraw: %s", err, text)
	}
	if !out.Truncated || !out.Stale || out.Total != 60 || len(out.Endpoints) >= 60 {
		t.Fatalf("unexpected truncation/stale metadata: %+v", out)
	}
}

func TestMaxCharsEnforcedAcrossTools(t *testing.T) {
	modRoot := t.TempDir()
	t.Setenv("GOWORK", "off")
	if err := os.WriteFile(filepath.Join(modRoot, "go.mod"), []byte("module example.org/budget\n\ngo 1.26.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var imports strings.Builder
	for i := range 20 {
		pkg := "pkg" + strconv.Itoa(i)
		dir := filepath.Join(modRoot, pkg)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, pkg+".go"), []byte("package "+pkg+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		imports.WriteString("\t_ \"example.org/budget/" + pkg + "\"\n")
	}
	mainSrc := "package budget\nimport (\n" + imports.String() + ")\n"
	if err := os.WriteFile(filepath.Join(modRoot, "main.go"), []byte(mainSrc), 0o644); err != nil {
		t.Fatal(err)
	}

	sess := connect(t, WithRoot(modRoot), WithMaxChars(160))
	text, isErr := callText(t, sess, "ggo_map", map[string]any{})
	if isErr || len(text) > 160 || !json.Valid([]byte(text)) {
		t.Fatalf("ggo_map exceeded MaxChars (%d): %s", len(text), text)
	}
	var mapRep struct {
		Truncated bool `json:"truncated"`
	}
	if err := json.Unmarshal([]byte(text), &mapRep); err != nil || !mapRep.Truncated {
		t.Fatalf("expected truncated=true when Dependencies trimmed: %s", text)
	}

	tiny := connect(t, WithRoot(modRoot), WithMaxChars(10))
	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"ggo_check", map[string]any{"mode": "audit"}},
		{"ggo_map", map[string]any{}},
	} {
		if _, isErr := callText(t, tiny, tc.name, tc.args); !isErr {
			t.Fatalf("%s must fail when MaxChars is too small for envelope", tc.name)
		}
	}

	root := t.TempDir()
	oldP := filepath.Join(root, "old.json")
	newP := filepath.Join(root, "new.json")
	_ = os.WriteFile(oldP, []byte(`{"openapi":"3.1.0","paths":{"/a":{"get":{"security":[]}}}}`), 0o644)
	_ = os.WriteFile(newP, []byte(`{"openapi":"3.1.0","paths":{}}`), 0o644)
	dsess := connect(t, WithRoot(root), WithMaxChars(120))
	dtext, disErr := callText(t, dsess, "ggo_delta", map[string]any{"old": "old.json", "new": "new.json"})
	if disErr || len(dtext) > 120 || !json.Valid([]byte(dtext)) {
		t.Fatalf("ggo_delta exceeded MaxChars (%d): %s", len(dtext), dtext)
	}
	tinyD := connect(t, WithRoot(root), WithMaxChars(10))
	if _, isErr := callText(t, tinyD, "ggo_delta", map[string]any{"old": "old.json", "new": "new.json"}); !isErr {
		t.Fatal("ggo_delta must fail when MaxChars is too small for envelope")
	}
	if _, isErr := callText(t, tinyD, "ggo_contract_snapshot", map[string]any{"snapshot": "old.json"}); !isErr {
		t.Fatal("ggo_contract_snapshot must fail when MaxChars is too small for envelope")
	}
}
