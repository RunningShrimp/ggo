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
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/RunningShrimp/ggo/analyzer"
	"github.com/RunningShrimp/ggo/cmd/ggo/mcp"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

const version = "1.8.0"

func main() { os.Exit(run(os.Args[1:])) }

func run(args []string) int {
	if len(args) == 0 {
		usage()
		return 2
	}
	commands := map[string]func([]string) int{
		"add": cmdAdd, "new": cmdNew, "gen": cmdGen,
		"check": cmdCheck, "map": cmdMap, "docs": cmdDocs,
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

func cmdCheck(args []string) int {
	fs := newFlags("ggo check")
	workspace := fs.Bool("workspace", false, "check all go.work modules")
	root := fs.String("root", ".", "project root")
	mode := fs.String("mode", analyzer.ModeDiff, "diff | audit")
	base := fs.String("base", "HEAD", "git diff base")
	format := fs.String("format", "text", "text | json")
	maxItems := fs.Int("max-items", 50, "max violations printed")
	config := fs.String("config", "", "path to ggo.json")
	if fs.Parse(args) != nil || fs.NArg() > 0 ||
		(*mode != analyzer.ModeDiff && *mode != analyzer.ModeAudit) ||
		(*format != "text" && *format != "json") {
		return 2
	}
	rep, err := analyzer.Run(analyzer.Options{
		Root: *root, Mode: *mode, DiffBase: *base,
		Workspace: *workspace, MaxItems: *maxItems, ConfigPath: *config,
	})
	if err != nil {
		if *format == "json" {
			_ = writeJSON(map[string]any{
				"tool": "ggo-analyzer", "mode": *mode, "passed": false, "error": err.Error(),
			}, false)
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

func cmdBaseline(args []string) int {
	if len(args) == 0 || args[0] != "prune" {
		return failMsg("ggo baseline", fmt.Errorf("usage: ggo baseline prune [--root=DIR] [--config=FILE]"))
	}
	fs := newFlags("ggo baseline prune")
	root := fs.String("root", ".", "project root")
	config := fs.String("config", "", "ggo.json path")
	format := fs.String("format", "text", "text|json")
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
	cfgRoot, err := os.OpenRoot(cfgDir)
	if err != nil {
		return failMsg("ggo baseline prune", err)
	}
	defer func() { _ = cfgRoot.Close() }()
	baseRel := ""
	if cfg.BaselinePath != "" {
		baseRel = filepath.Clean(cfg.BaselinePath)
		if filepath.IsAbs(cfg.BaselinePath) || !filepath.IsLocal(baseRel) {
			return failMsg("ggo baseline prune", fmt.Errorf("baseline path %q must stay within config dir", cfg.BaselinePath))
		}
		if fi, err := cfgRoot.Lstat(baseRel); err == nil && !fi.Mode().IsRegular() {
			return failMsg("ggo baseline prune", fmt.Errorf("baseline %q must be a regular file", baseRel))
		}
	}
	var base analyzer.Baseline
	if baseRel != "" {
		bf, berr := cfgRoot.OpenFile(baseRel, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
		if berr != nil && !errors.Is(berr, os.ErrNotExist) {
			return failMsg("ggo baseline prune", berr)
		}
		if berr == nil {
			fi, serr := bf.Stat()
			_ = bf.Close()
			if serr != nil || !fi.Mode().IsRegular() {
				return failMsg("ggo baseline prune", fmt.Errorf("baseline %q must be a regular file", baseRel))
			}
			base, err = analyzer.LoadBaseline(cfgDir, baseRel)
			if err != nil {
				return failMsg("ggo baseline prune", err)
			}
		}
	}
	rep, err := analyzer.Run(analyzer.Options{
		Root: rootAbs, Mode: analyzer.ModeAudit, ConfigPath: cfgPath, MaxItems: 100000,
	})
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
	if removed > 0 && baseRel != "" {
		if err := replaceFile(cfgRoot, baseRel, analyzer.BaselineJSON(kept)); err != nil {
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
	root := fs.String("root", ".", "project root")
	maxChars := fs.Int("max-chars", 12000, "max chars")
	timeout := fs.Int("test-timeout", 120, "test timeout seconds")
	allowPorts := fs.String("smoke-allow-ports", "", "comma-separated privileged or local ports permitted for smoke calls")
	if fs.Parse(args) != nil || fs.NArg() > 0 {
		return 2
	}
	opts := []mcp.Option{mcp.WithRoot(*root), mcp.WithMaxChars(*maxChars), mcp.WithTestTimeout(*timeout)}
	if strings.TrimSpace(*allowPorts) != "" {
		var ports []int
		for part := range strings.SplitSeq(*allowPorts, ",") {
			p, err := strconv.Atoi(strings.TrimSpace(part))
			if err != nil {
				return failMsg("ggo mcp", fmt.Errorf("invalid --smoke-allow-ports entry %q", part))
			}
			ports = append(ports, p)
		}
		opts = append(opts, mcp.WithSmokeAllowPorts(ports...))
	}
	srv, err := mcp.NewServer(opts...)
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
  ggo new <app> [flags]             scaffold Clean Arch starter project
  ggo add <contrib> [flags]         add a catalog adapter (--root=DIR, --dry-run)
  ggo gen adapter <port> <name>     scaffold an independent adapter (--root=DIR)
  ggo gen module <name>             generate vertical-slice module
  ggo check [flags]                 run analyzer gate (--workspace, --config=ggo.json)
  ggo map [flags]                   AST route/auth/dep map (--workspace, --snapshot)
  ggo docs [flags]                  emit OpenAPI and llms indexes
  ggo delta [flags]                 contract diff (--kind=openapi|proto|asyncapi)
  ggo baseline prune [flags]        remove stale baseline entries
  ggo mcp [flags]                   run official MCP SDK stdio server
  ggo version | help                print version or help
Exit codes: 0 pass, 1 fail/diff, 2 usage/config, 3 missing dependency.
`)
}
