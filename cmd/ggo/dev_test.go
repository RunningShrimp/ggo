package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestDevCLI(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	cfg := filepath.Join(dir, "ggo.dev.yaml")
	writeAdapterFile(t, dir, "ggo.dev.yaml", "version: 1\nproject: cli\ndashboard: {enabled: false}\n")
	args := []string{"dev", "status", "--format=json", "--config", cfg}
	var rc int
	capture := func() string { return captureStdout(t, func() { rc = run(args) }) }
	if result := capture(); rc != 3 || !json.Valid([]byte(result)) {
		t.Fatalf("missing podman %d: %s", rc, result)
	}
	if err := os.WriteFile(filepath.Join(dir, "podman"), []byte("#!/bin/sh\ncase $1 in info) echo true;; ps) echo '[]';; *) exit 2;; esac\n"), 0755); err != nil {
		t.Fatal(err)
	}
	var report struct {
		Project    string
		Containers map[string]string
		Services   map[string]int
	}
	if result := capture(); rc != 0 || json.Unmarshal([]byte(result), &report) != nil || report.Project != "cli" || report.Services == nil || report.Containers == nil {
		t.Fatalf("status %d: %s", rc, result)
	}
	args[1] = "down"
	if result := capture(); rc != 0 || !json.Valid([]byte(result)) {
		t.Fatalf("down %d: %s", rc, result)
	}
}
