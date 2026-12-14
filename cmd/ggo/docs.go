package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// cmdDocs implements `ggo docs llms`: a short llms.txt index rendered from
// the same trusted snapshot. The output directory must already exist and be
// empty; the artifact is built fully in memory and only written after every
// guard (size, deadline, no-unknown-scheme) has passed, so an exceeded limit
// never leaves a partial file behind.
func cmdDocs(args []string) int {
	start := time.Now()
	if len(args) == 0 || args[0] != "llms" {
		fmt.Fprintln(os.Stderr, "ggo docs: unknown subcommand; usage: ggo docs llms --snapshot SNAP --out DIR")
		return 2
	}
	args = args[1:]
	fs := flag.NewFlagSet("ggo docs", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	snapshot := fs.String("snapshot", "", "path to the OpenAPI snapshot exported by an app test")
	out := fs.String("out", "", "existing empty output directory")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "ggo docs: unexpected positional arguments: %v\n", fs.Args())
		return 2
	}
	if *snapshot == "" || *out == "" {
		fmt.Fprintln(os.Stderr, "ggo docs llms: --snapshot and --out are required")
		return 2
	}
	if err := requireEmptyDir(*out); err != nil {
		fmt.Fprintf(os.Stderr, "ggo docs llms: %v\n", err)
		return 2
	}
	doc, eps, err := loadSnapshot(*snapshot)
	if err != nil {
		return refuseExport("ggo docs llms", err)
	}
	content, err := renderLLMs(doc, eps)
	if err != nil {
		return refuseExport("ggo docs llms", err)
	}
	if len(content) >= maxLLMsBytes {
		return refuseExport("ggo docs llms", refuse("llms.txt would be %d bytes, limit is %d", len(content), maxLLMsBytes))
	}
	if err := checkDeadline(start); err != nil {
		return refuseExport("ggo docs llms", err)
	}
	target := filepath.Join(*out, "llms.txt")
	if err := os.WriteFile(target, content, 0o644); err != nil {
		fmt.Fprintf(os.Stderr, "ggo docs llms: write: %v\n", err)
		return 2
	}
	fmt.Printf("wrote %s (%d bytes)\n", target, len(content))
	return 0
}

func requireEmptyDir(dir string) error {
	st, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("output directory not usable: %v", err)
	}
	if !st.IsDir() {
		return fmt.Errorf("output %s is not a directory", dir)
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("output directory not listable: %v", err)
	}
	if len(ents) != 0 {
		return fmt.Errorf("output directory %s must be empty", dir)
	}
	return nil
}

// renderLLMs builds the whole artifact in memory from whitelisted fields
// only: no descriptions, no scheme types, no prose from the snapshot.
func renderLLMs(doc *snapshotDoc, eps []endpoint) ([]byte, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\n", doc.Info.Title)
	fmt.Fprintf(&b, "API version: %s; OpenAPI: %s\n\n", doc.Info.Version, openAPIVersion)
	fmt.Fprintf(&b, "## Endpoints\n\n")
	for _, ep := range eps {
		fmt.Fprintf(&b, "- %s %s — %s\n", ep.Method, ep.Path, authSummary(ep))
	}
	text := b.String()
	for _, leak := range []string{"secret", "password", "credential"} {
		if strings.Contains(strings.ToLower(text), leak) {
			return nil, refuse("rendered index contains sensitive term %q; refusing to emit", leak)
		}
	}
	return []byte(text), nil
}
