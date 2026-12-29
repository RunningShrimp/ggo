package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDevCLI(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	cfg := filepath.Join(dir, "ggo.dev.yaml")
	writeAdapterFile(t, dir, "ggo.dev.yaml", "version: 1\nproject: cli\ndashboard: {enabled: false}\n")

	// compose subcommand works without podman installed.
	var rc int
	out := captureStdout(t, func() { rc = run([]string{"dev", "compose", "--config", cfg}) })
	if rc != 0 || !strings.Contains(out, "name: cli") {
		t.Fatalf("compose rc=%d: %s", rc, out)
	}
	if _, err := os.Stat(filepath.Join(dir, "compose.yaml")); err != nil {
		t.Fatalf("expected compose.yaml written: %v", err)
	}

	args := []string{"dev", "status", "--format=json", "--config", cfg}
	capture := func() string { return captureStdout(t, func() { rc = run(args) }) }
	if result := capture(); rc != 3 || !json.Valid([]byte(result)) {
		t.Fatalf("missing podman %d: %s", rc, result)
	}

	script := `#!/bin/sh
case "$1" in
  info) echo true;;
  compose)
    shift
    while [ "$1" != "ps" ] && [ "$1" != "up" ] && [ "$1" != "down" ]; do shift; done
    case "$1" in
      ps) echo '[{"Service":"dashboard","State":"running"}]';;
      up|down) exit 0;;
      *) exit 2;;
    esac
    ;;
  *) exit 2;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Project    string            `json:"project"`
		Containers map[string]string `json:"containers"`
	}
	if result := capture(); rc != 0 || json.Unmarshal([]byte(result), &report) != nil ||
		report.Project != "cli" || report.Containers["dashboard"] != "running" {
		t.Fatalf("status %d: %s", rc, result)
	}
	args[1] = "up"
	if result := capture(); rc != 0 || !strings.Contains(result, `"started": true`) {
		t.Fatalf("up %d: %s", rc, result)
	}
	args[1] = "down"
	if result := capture(); rc != 0 || !strings.Contains(result, `"stopped": true`) {
		t.Fatalf("down %d: %s", rc, result)
	}
}
