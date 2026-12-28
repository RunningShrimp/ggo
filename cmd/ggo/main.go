// Command ggo is the headless framework harness CLI.
// Exit codes: 0 passed, 1 violations/failure, 2 usage/config error, 3 missing dependency.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/RunningShrimp/ggo/analyzer"
	"github.com/RunningShrimp/ggo/cmd/ggo/internal/dev"
	"github.com/RunningShrimp/ggo/cmd/ggo/mcp"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

const version = "1.6.0"

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) == 0 {
		usage()
		return 2
	}
	commands := map[string]func([]string) int{
		"dev": cmdDev, "add": cmdAdd, "new": cmdNew, "gen": cmdGen,
		"check": cmdCheck, "map": cmdMap, "docs": cmdDocs, "sdk": cmdSDK,
		"delta": cmdDelta, "baseline": cmdBaseline, "mcp": cmdMCP,
	}
	if fn := commands[args[0]]; fn != nil {
		return fn(args[1:])
	}
	switch args[0] {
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

func cmdDev(args []string) int {
	op := "run"
	if len(args) > 0 && (args[0] == "down" || args[0] == "status") {
		op, args = args[0], args[1:]
	}
	fs := newFlags("ggo dev")
	config := fs.String("config", "ggo.dev.yaml", "project configuration")
	format := fs.String("format", "text", "text|json")
	if fs.Parse(args) != nil || fs.NArg() != 0 || (*format != "text" && *format != "json") {
		return 2
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	r, err := dev.NewRunner(ctx, dev.WithConfigPath(*config))
	if errors.Is(err, exec.ErrNotFound) {
		return missingTool(*format, "ggo-dev", "podman")
	}
	var status dev.StatusReport
	if err == nil {
		switch op {
		case "status":
			status, err = r.Status(ctx)
		case "down":
			err = r.Down(ctx, true)
		case "run":
			err = r.Run(ctx)
		}
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "ggo dev:", err)
		return 1
	}
	if op == "status" {
		if *format == "json" {
			return writeJSON(status, false)
		}
		fmt.Printf("%s containers=%v services=%v\n", status.Project, status.Containers, status.Services)
	} else if *format == "json" {
		return writeJSON(map[string]bool{"stopped": true}, false)
	}
	return 0
}

func cmdCheck(args []string) int {
	fs := newFlags("ggo check")
	workspace := fs.Bool("workspace", false, "check all go.work modules")
	root := fs.String("root", ".", "project root")
	mode := fs.String("mode", analyzer.ModeDiff, "diff | audit")
	base := fs.String("base", "HEAD", "git diff base")
	format := fs.String("format", "text", "text | json")
	maxItems := fs.Int("max-items", 50, "max violations printed")
	config := fs.String("config", "", "path to ggo.json")
	if fs.Parse(args) != nil || fs.NArg() > 0 || (*mode != analyzer.ModeDiff && *mode != analyzer.ModeAudit) || (*format != "text" && *format != "json") {
		return 2
	}
	rep, err := analyzer.Run(analyzer.Options{Root: *root, Mode: *mode, DiffBase: *base, Workspace: *workspace, MaxItems: *maxItems, ConfigPath: *config})
	if err != nil {
		if *format == "json" {
			_ = writeJSON(map[string]any{"tool": "ggo-analyzer", "mode": *mode, "passed": false, "error": err.Error()}, false)
			return 2
		}
		return failMsg("ggo check", err)
	}
	if *format == "json" {
		if rc := writeJSON(rep, false); rc != 0 {
			return rc
		}
	} else {
		fmt.Printf("ggo %s (%s): passed=%v — %d violation(s)\n", rep.Tool, rep.Mode, rep.Passed, rep.Total)
		for _, v := range rep.Violations {
			fmt.Printf("  %s:%d:%d [%s/%s] %s\n", v.Path, v.Line, v.Column, v.Rule, v.Severity, v.Reason)
		}
		for _, h := range rep.PruneHints {
			fmt.Printf("  prune: %s\n", h)
		}
	}
	if rep.Passed {
		return 0
	}
	return 1
}

func missingTool(format, command, tool string) int {
	if format == "json" {
		_ = writeJSON(map[string]any{"tool": command, "error": "missing external dependency", "dependency": tool}, false)
	} else {
		fmt.Fprintf(os.Stderr, "%s: %q not found in PATH\n", command, tool)
	}
	return 3
}

func cmdSDK(args []string) int {
	if len(args) == 0 || args[0] != "gen" {
		return failMsg("ggo sdk", fmt.Errorf("usage: ggo sdk gen --lang go|java|ts --spec FILE --out DIR"))
	}
	fs := newFlags("ggo sdk gen")
	lang, spec, out, format := fs.String("lang", "", "go|java|ts"), fs.String("spec", "", "OpenAPI spec"), fs.String("out", "", "output dir"), fs.String("format", "text", "text|json")
	if fs.Parse(args[1:]) != nil || fs.NArg() > 0 || *spec == "" || strings.HasPrefix(*spec, "-") || *out == "" || (*format != "text" && *format != "json") {
		return 2
	}
	var tool string
	var toolArgs []string
	switch *lang {
	case "go":
		tool, toolArgs = "oapi-codegen", []string{"-package", "sdk", "-generate", "types,client", "-o", filepath.Join(*out, "client.go"), *spec}
	case "java", "ts":
		generator := map[string]string{"java": "java", "ts": "typescript-fetch"}[*lang]
		tool, toolArgs = "openapi-generator", []string{"generate", "-g", generator, "-i", *spec, "-o", *out}
	default:
		return failMsg("ggo sdk gen", fmt.Errorf("--lang must be go|java|ts, got %q", *lang))
	}
	if _, err := os.Stat(*spec); err != nil {
		return failMsg("ggo sdk gen", err)
	}
	bin, err := exec.LookPath(tool)
	if err != nil {
		return missingTool(*format, "ggo-sdk", tool)
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return failMsg("ggo sdk gen", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if output, err := exec.CommandContext(ctx, bin, toolArgs...).CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "ggo sdk gen: %s failed: %v\n%s\n", tool, err, output)
		return 1
	}
	if *format == "json" {
		return writeJSON(map[string]any{"tool": "ggo-sdk", "lang": *lang, "out": *out, "generator": tool}, false)
	}
	fmt.Printf("generated %s SDK in %s using %s\n", *lang, *out, tool)
	return 0
}

func cmdBaseline(args []string) int {
	if len(args) == 0 || args[0] != "prune" {
		return failMsg("ggo baseline", fmt.Errorf("usage: ggo baseline prune [--root=DIR] [--config=FILE]"))
	}
	fs := newFlags("ggo baseline prune")
	root, config, format := fs.String("root", ".", "project root"), fs.String("config", "", "ggo.json path"), fs.String("format", "text", "text|json")
	if fs.Parse(args[1:]) != nil || fs.NArg() > 0 || (*format != "text" && *format != "json") {
		return 2
	}
	rootAbs, err := filepath.Abs(*root)
	if err != nil {
		return failMsg("ggo baseline prune", err)
	}
	cfgPath := *config
	if cfgPath == "" {
		cfgPath = filepath.Join(rootAbs, "ggo.json")
		for dir := rootAbs; ; dir = filepath.Dir(dir) {
			if _, err := os.Stat(filepath.Join(dir, "ggo.json")); !errors.Is(err, os.ErrNotExist) {
				cfgPath = filepath.Join(dir, "ggo.json")
				break
			}
			if filepath.Dir(dir) == dir {
				break
			}
		}
	}
	cfg, err := analyzer.LoadConfig(cfgPath)
	if err != nil {
		return failMsg("ggo baseline prune", err)
	}
	cfgDir := filepath.Dir(cfgPath)
	base, err := analyzer.LoadBaseline(cfgDir, cfg.BaselinePath)
	if err != nil {
		return failMsg("ggo baseline prune", err)
	}
	rep, err := analyzer.Run(analyzer.Options{Root: rootAbs, Mode: analyzer.ModeAudit, ConfigPath: cfgPath, MaxItems: 100000})
	if err != nil {
		return failMsg("ggo baseline prune", err)
	}
	if slices.ContainsFunc(rep.Violations, func(v analyzer.Violation) bool { return v.Rule == "GOCOMPILE" }) {
		fmt.Fprintln(os.Stderr, "ggo baseline prune: refusing to prune while GOCOMPILE errors exist")
		return 1
	}
	stale := map[string]int{}
	for _, fp := range rep.StaleFingerprints {
		stale[fp]++
	}
	now, kept, removed := time.Now(), []analyzer.BaselineEntry{}, 0
	for _, e := range base.Entries {
		exp, perr := time.Parse(time.RFC3339, e.ExpiresAt)
		if perr == nil && !now.After(exp) && stale[e.Fingerprint] > 0 {
			stale[e.Fingerprint]--
			removed++
			continue
		}
		kept = append(kept, e)
	}
	if removed > 0 && base.Path != "" {
		target := base.Path
		if !filepath.IsAbs(target) {
			target = filepath.Join(cfgDir, target)
		}
		if err := os.WriteFile(target, analyzer.BaselineJSON(kept), 0o644); err != nil {
			return failMsg("ggo baseline prune", err)
		}
	}
	if *format == "json" {
		return writeJSON(map[string]any{"tool": "ggo-baseline", "removed": removed, "kept": len(kept)}, false)
	}
	fmt.Printf("pruned %d stale baseline entry(ies), kept %d\n", removed, len(kept))
	return 0
}

func cmdMCP(args []string) int {
	fs := newFlags("ggo mcp")
	root, maxChars, timeout := fs.String("root", ".", "project root"), fs.Int("max-chars", 12000, "max chars"), fs.Int("test-timeout", 120, "test timeout seconds")
	if fs.Parse(args) != nil || fs.NArg() > 0 {
		return 2
	}
	srv, err := mcp.NewServer(mcp.WithRoot(*root), mcp.WithMaxChars(*maxChars), mcp.WithTestTimeout(*timeout))
	if err != nil {
		return failMsg("ggo mcp", err)
	}
	if err := srv.Run(context.Background(), &sdkmcp.StdioTransport{}); err != nil {
		return failMsg("ggo mcp", err)
	}
	return 0
}

func writeJSON(v any, compact bool) int {
	enc := json.NewEncoder(os.Stdout)
	if !compact {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(v); err != nil {
		return failMsg("ggo", err)
	}
	return 0
}

func newFlags(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}

func failMsg(cmd string, err error) int {
	fmt.Fprintf(os.Stderr, "%s: %v\n", cmd, err)
	return 2
}

func usage() {
	fmt.Print(`ggo — gGo framework harness CLI
Usage:
  ggo dev [status|down]       manage local services (--config=ggo.dev.yaml)
  ggo new <app> [flags]       scaffold Clean Arch starter project
  ggo add <contrib> [flags]   add a catalog adapter (--root=DIR, --dry-run)
  ggo gen adapter <port> <name>  scaffold an independent adapter (--root=DIR)
  ggo gen module <name>       generate vertical-slice module
  ggo check [flags]           run analyzer gate (--workspace, --config=ggo.json)
  ggo map [flags]             AST route/auth/dep map (--workspace, --snapshot)
  ggo docs [flags]            emit OpenAPI, llms indexes and optional telemetry (--otel-weaver, --weaver-check)
  ggo sdk gen [flags]         wrap oapi-codegen / openapi-generator
  ggo delta [flags]           contract diff (--kind=openapi|proto|asyncapi)
  ggo baseline prune [flags]  remove stale baseline entries
  ggo mcp [flags]             run official MCP SDK stdio server
  ggo version | help          print version or help
Exit codes: 0 pass, 1 fail/diff, 2 usage/config, 3 missing dependency.
`)
}
