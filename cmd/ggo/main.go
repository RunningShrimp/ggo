// Command ggo is the framework gate CLI. Phase 2 contract (docs/
// harness-and-boundaries.md §3): `ggo check --mode=diff --format=json`
// enforces zero new drift; audit mode reports full debt. Exit codes:
// 0 gate passed, 1 violations present, 2 usage or infra error.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"

	"github.com/RunningShrimp/ggo/analyzer"
)

const version = "0.3.0"

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	if len(args) == 0 {
		usage()
		return 2
	}
	switch args[0] {
	case "check":
		return cmdCheck(args[1:])
	case "map":
		return cmdMap(args[1:])
	case "docs":
		return cmdDocs(args[1:])
	case "delta":
		return cmdDelta(args[1:])
	case "mcp":
		return cmdMCP(args[1:])
	case "version":
		fmt.Printf("ggo %s\n", version)
		return 0
	case "help", "-h", "--help":
		usage()
		return 0
	default:
		fmt.Fprintf(os.Stderr, "ggo: unknown command %q\n\n", args[0])
		usage()
		return 2
	}
}

func cmdCheck(args []string) int {
	fs := flag.NewFlagSet("ggo check", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", ".", "project root to analyze")
	mode := fs.String("mode", analyzer.ModeDiff, "gate mode: diff (changed files only) | audit (all files)")
	base := fs.String("base", "HEAD", "git ref diff mode compares against")
	format := fs.String("format", "text", "output format: text | json")
	maxItems := fs.Int("max-items", 50, "maximum violations printed")
	config := fs.String("config", "", "path to ggo.yaml (default: search upward from --root)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "ggo check: unexpected positional arguments: %v\n", fs.Args())
		return 2
	}
	if *mode != analyzer.ModeDiff && *mode != analyzer.ModeAudit {
		fmt.Fprintf(os.Stderr, "ggo check: --mode must be diff|audit, got %q\n", *mode)
		return 2
	}
	if *format != "text" && *format != "json" {
		fmt.Fprintf(os.Stderr, "ggo check: --format must be text|json, got %q\n", *format)
		return 2
	}

	rep, err := analyzer.Run(analyzer.Options{
		Root:       *root,
		Mode:       *mode,
		DiffBase:   *base,
		MaxItems:   *maxItems,
		ConfigPath: *config,
	})
	if err != nil {
		if *format == "json" {
			out := map[string]any{"tool": "ggo-analyzer", "mode": *mode, "passed": false, "error": err.Error()}
			enc := json.NewEncoder(os.Stdout)
			enc.SetIndent("", "  ")
			_ = enc.Encode(out)
		} else {
			fmt.Fprintf(os.Stderr, "ggo check: %v\n", err)
		}
		return 2
	}

	switch *format {
	case "json":
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintf(os.Stderr, "ggo check: encode report: %v\n", err)
			return 2
		}
	default:
		printText(rep)
	}
	if rep.Passed {
		return 0
	}
	return 1
}

func printText(rep analyzer.Report) {
	verdict := "PASS"
	if !rep.Passed {
		verdict = "FAIL"
	}
	fmt.Printf("ggo %s (%s): %s — %d violation(s)\n", rep.Tool, rep.Mode, verdict, rep.Total)
	for _, v := range rep.Violations {
		fmt.Printf("  %s:%d:%d [%s/%s] %s\n", v.Path, v.Line, v.Column, v.Rule, v.Severity, v.Reason)
		fmt.Printf("    | %s\n", v.Context)
		if v.SuggestedFix != "" {
			fmt.Printf("    fix: %s\n", v.SuggestedFix)
		}
	}
	if rep.Truncated {
		fmt.Printf("  ... output truncated at %d items (total %d); raise --max-items to see more\n", len(rep.Violations), rep.Total)
	}
	for _, h := range rep.PruneHints {
		fmt.Printf("  prune: %s\n", h)
	}
}

func usage() {
	fmt.Print(`ggo — gGo framework gate CLI

Usage:
  ggo check [flags]     run the analyzer gate
  ggo map [flags]       render a compact route map from a snapshot
  ggo docs llms [flags] render llms.txt from a snapshot
  ggo delta [flags]    compare two contract snapshots
  ggo version           print the CLI version
  ggo help              this text

Check flags:
  --root DIR        project root to analyze (default ".")
  --mode MODE       diff (changed files only, default) | audit (all files)
  --base REF        git ref diff mode compares against (default HEAD)
  --format FMT      text | json (default text)
  --max-items N     maximum violations printed (default 50)
  --config FILE     ggo.yaml override (default: search upward from --root)

Exit codes: 0 gate passed, 1 violations found, 2 usage or infrastructure error.
`)
}
