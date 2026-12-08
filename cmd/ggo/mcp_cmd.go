package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/ggo-framework/ggo/cmd/ggo/mcp"
)

// cmdMCP 启动 stdio MCP server（docs/harness-and-boundaries.md §4）。
func cmdMCP(args []string) int {
	fs := flag.NewFlagSet("ggo mcp", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	root := fs.String("root", ".", "project root exposed to the agent")
	maxChars := fs.Int("max-chars", 12000, "max characters per tool output")
	testTimeout := fs.Int("test-timeout", 120, "go test timeout seconds")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(os.Stderr, "ggo mcp: unexpected positional arguments: %v\n", fs.Args())
		return 2
	}
	if fi, err := os.Stat(*root); err != nil || !fi.IsDir() {
		fmt.Fprintf(os.Stderr, "ggo mcp: --root %q is not a directory\n", *root)
		return 2
	}
	srv := mcp.NewServer(mcp.Options{
		Root:        *root,
		MaxChars:    *maxChars,
		TestTimeout: *testTimeout,
	}, os.Stdout)
	if err := srv.Serve(os.Stdin); err != nil {
		fmt.Fprintf(os.Stderr, "ggo mcp: %v\n", err)
		return 2
	}
	return 0
}
