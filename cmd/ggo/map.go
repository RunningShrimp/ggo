package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"
)

// cmdMap implements `ggo map`: a compact route map rendered from a trusted
// snapshot. It reads only --snapshot, refuses undeclared schemes, and emits
// deterministic output (sorted rows; JSON key order fixed by the struct).
func cmdMap(args []string) int {
	start := time.Now()
	fs := flag.NewFlagSet("ggo map", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	snapshot := fs.String("snapshot", "", "path to the OpenAPI snapshot exported by an app test")
	compact := fs.Bool("compact", false, "emit compact JSON without indentation")
	format := fs.String("format", "json", "output format: json | text")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "ggo map: unexpected positional arguments: %v\n", fs.Args())
		return 2
	}
	if *snapshot == "" {
		fmt.Fprintln(os.Stderr, "ggo map: --snapshot is required")
		return 2
	}
	if *format != "json" && *format != "text" {
		fmt.Fprintf(os.Stderr, "ggo map: --format must be json|text, got %q\n", *format)
		return 2
	}
	_, eps, err := loadSnapshot(*snapshot)
	if err != nil {
		return refuseExport("ggo map", err)
	}
	if err := checkDeadline(start); err != nil {
		return refuseExport("ggo map", err)
	}
	if *format == "text" {
		for _, ep := range eps {
			fmt.Printf("%s %s %s\n", ep.Method, ep.Path, authSummary(ep))
		}
		return 0
	}
	enc := json.NewEncoder(os.Stdout)
	if !*compact {
		enc.SetIndent("", "  ")
	}
	out := map[string]any{
		"tool":      "ggo-map",
		"openapi":   openAPIVersion,
		"count":     len(eps),
		"endpoints": eps,
	}
	if err := enc.Encode(out); err != nil {
		fmt.Fprintf(os.Stderr, "ggo map: encode: %v\n", err)
		return 2
	}
	return 0
}

// authSummary renders one stable auth clause; unknown permission state can
// not be rendered as public (docs/roadmap-2027.md Must row for B).
func authSummary(ep endpoint) string {
	if len(opSecurity(ep)) == 0 {
		return "public"
	}
	return authClause(ep)
}

func opSecurity(ep endpoint) []string {
	if ep.Scheme == "" && len(ep.Perms) == 0 {
		return nil
	}
	return []string{ep.Scheme}
}

func authClause(ep endpoint) string {
	if ep.Scheme == "" {
		return "auth: required"
	}
	if len(ep.Perms) == 0 {
		return "auth: " + ep.Scheme
	}
	return "auth: " + ep.Scheme + " [" + joinPerms(ep.Perms) + "]"
}

func joinPerms(perms []string) string {
	joined := ""
	for i, p := range perms {
		if i > 0 {
			joined += ","
		}
		joined += p
	}
	return joined
}

// refuseExport prints the contract refusal and maps it to exit code 1
// (violations present), keeping 2 for usage and infrastructure errors.
func refuseExport(cmd string, err error) int {
	fmt.Fprintf(os.Stderr, "%s: %v\n", cmd, err)
	if _, ok := err.(*exportError); ok {
		return 1
	}
	return 2
}
