package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRunBehaviorTestBlocksFlags(t *testing.T) {
	srv := NewServer(Options{Root: t.TempDir(), TestTimeout: 10}, &bytes.Buffer{})
	badTargets := []string{
		"-exec=sh -c id",
		"-toolexec=id",
		"std",
		"all",
		"../x",
		"./../x",
		"./foo/../bar",
		"/etc",
		"./.../foo",
		"",
	}
	for _, target := range badTargets {
		t.Run("target="+target, func(t *testing.T) {
			_, err := srv.runBehaviorTest(target)
			if err == nil {
				t.Fatalf("expected target %q to be rejected", target)
			}
			if target != "" && !strings.Contains(err.Error(), "module-relative") {
				t.Fatalf("expected module-relative rejection for %q, got %v", target, err)
			}
		})
	}
	for _, valid := range []string{".", "./...", "./core", "./core/...", "./examples/order"} {
		if !isValidTestTarget(valid) {
			t.Fatalf("expected valid target %q to be accepted", valid)
		}
	}

	// Verify a valid subpackage target actually executes that subpackage (not ".").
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
	modSrv := NewServer(Options{Root: modRoot, TestTimeout: 30}, &bytes.Buffer{})
	out, err := modSrv.runBehaviorTest("./sub")
	if err != nil {
		t.Fatalf("unexpected error running ./sub: %v", err)
	}
	if !strings.Contains(out, "sub-ran") || !strings.Contains(out, "exit=1") {
		t.Fatalf("expected ./sub test to execute and fail with sub-ran, got:\n%s", out)
	}
}

func TestContractSnapshotConfinedToRoot(t *testing.T) {
	root := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.json")
	if err := os.WriteFile(outsideFile, []byte(`{"openapi":"3.1.0","paths":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}

	// Symlink inside root pointing outside root.
	symlinkPath := filepath.Join(root, "escape.json")
	if err := os.Symlink(outsideFile, symlinkPath); err != nil {
		t.Fatal(err)
	}

	// File exceeding 8 MiB inside root.
	hugePath := filepath.Join(root, "huge.json")
	f, err := os.Create(hugePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate((8 << 20) + 1); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	srv := NewServer(Options{Root: root}, &bytes.Buffer{})
	cases := []struct {
		name string
		path string
	}{
		{"etc_hosts", "/etc/hosts"},
		{"relative_traversal", "../../secret.json"},
		{"absolute_outside", outsideFile},
		{"symlink_escape", symlinkPath},
		{"symlink_escape_rel", "escape.json"},
		{"oversized_rel", "huge.json"},
		{"oversized_abs", hugePath},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := srv.contractSnapshot(tc.path)
			if err == nil {
				t.Fatalf("expected snapshot %q to be rejected", tc.path)
			}
			if strings.Contains(err.Error(), "parse snapshot") {
				t.Fatalf("snapshot %q should be rejected before JSON parsing, got: %v", tc.path, err)
			}
		})
	}
}

type errReader struct {
	err error
}

func (e errReader) Read([]byte) (int, error) {
	return 0, e.err
}

func TestMCPServeHandlesMalformedJSONWithoutLoop(t *testing.T) {
	var out bytes.Buffer
	srv := NewServer(Options{Root: t.TempDir()}, &out)
	input := "{bad\n{\"jsonrpc\":\"2.0\",\"id\":2,\"method\":\"ping\"}\n"

	done := make(chan error, 1)
	go func() {
		done <- srv.Serve(strings.NewReader(input))
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve returned unexpected error: %v", err)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("Serve did not finish within 100ms (possible infinite loop on malformed JSON)")
	}

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("want 2 responses, got %d: %q", len(lines), out.String())
	}

	var r0, r1 map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &r0); err != nil {
		t.Fatalf("parse first response: %v (%s)", err, lines[0])
	}
	errObj, ok := r0["error"].(map[string]any)
	if !ok || errObj["code"].(float64) != -32700 {
		t.Fatalf("expected -32700 parse error on first response, got %v", r0)
	}

	if err := json.Unmarshal([]byte(lines[1]), &r1); err != nil {
		t.Fatalf("parse second response: %v (%s)", err, lines[1])
	}
	if r1["id"].(float64) != 2 || r1["error"] != nil {
		t.Fatalf("expected valid ping response for id 2, got %v", r1)
	}

	// Non-EOF I/O error must return immediately without looping.
	sentinel := errors.New("broken pipe")
	errDone := make(chan error, 1)
	go func() {
		errDone <- srv.Serve(errReader{err: sentinel})
	}()
	select {
	case err := <-errDone:
		if !errors.Is(err, sentinel) {
			t.Fatalf("expected sentinel error %v, got %v", sentinel, err)
		}
	case <-time.After(100 * time.Millisecond):
		t.Fatal("Serve spun on non-EOF I/O error")
	}

	// Oversized line returns -32700 without OOM; trailing line without '\n' still dispatches.
	var out2 bytes.Buffer
	srv2 := NewServer(Options{Root: t.TempDir()}, &out2)
	hugeInput := strings.Repeat("a", maxRequestLineBytes+128) + "\n{\"jsonrpc\":\"2.0\",\"id\":3,\"method\":\"ping\"}"
	if err := srv2.Serve(strings.NewReader(hugeInput)); err != nil {
		t.Fatalf("Serve oversized+EOF: %v", err)
	}
	lines2 := strings.Split(strings.TrimSpace(out2.String()), "\n")
	if len(lines2) != 2 {
		t.Fatalf("want 2 responses for oversized+ping, got %d: %q", len(lines2), out2.String())
	}
	if !strings.Contains(lines2[0], "-32700") || !strings.Contains(lines2[1], `"id":3`) {
		t.Fatalf("unexpected oversized responses: %q", lines2)
	}
}
