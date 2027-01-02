// Package mcp exposes the gGo harness over github.com/modelcontextprotocol/go-sdk/mcp.
package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/RunningShrimp/ggo/analyzer"
	"github.com/RunningShrimp/ggo/cmd/ggo/internal/contract"
	sdkmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Options configures the gGo MCP harness server.
type Options struct {
	Root            string
	MaxChars        int
	TestTimeout     int
	SmokeAllowPorts map[uint16]bool
}

// Option mutates Options when constructing a server with NewServer.
type Option func(*Options) error

func checked(valid bool, msg string, set func(*Options)) Option {
	return func(o *Options) error {
		if !valid {
			return errors.New(msg)
		}
		set(o)
		return nil
	}
}

// WithRoot sets the confined workspace directory served by MCP tools.
func WithRoot(dir string) Option {
	return checked(strings.TrimSpace(dir) != "", "root must not be empty", func(o *Options) { o.Root = dir })
}

// WithMaxChars sets the serialized JSON output budget in bytes.
func WithMaxChars(n int) Option {
	return checked(n > 0, "max-chars must be positive", func(o *Options) { o.MaxChars = n })
}

// WithTestTimeout sets the per-invocation timeout in seconds for ggo_run_behavior_test.
func WithTestTimeout(sec int) Option {
	return checked(sec > 0, "test-timeout must be positive", func(o *Options) { o.TestTimeout = sec })
}

// WithSmokeAllowPorts permits ggo_smoke_call to reach otherwise blocked privileged or local service ports.
func WithSmokeAllowPorts(ports ...int) Option {
	return func(o *Options) error {
		if o.SmokeAllowPorts == nil {
			o.SmokeAllowPorts = map[uint16]bool{}
		}
		for _, p := range ports {
			if p < 1 || p > 65535 {
				return fmt.Errorf("invalid smoke allow port %d", p)
			}
			o.SmokeAllowPorts[uint16(p)] = true
		}
		return nil
	}
}

type harness struct{ opts Options }

// NewServer constructs an MCP server exposing the 6 gGo harness tools.
func NewServer(opts ...Option) (*sdkmcp.Server, error) {
	o := Options{Root: ".", MaxChars: 12000, TestTimeout: 120}
	for _, fn := range opts {
		if fn != nil {
			if err := fn(&o); err != nil {
				return nil, err
			}
		}
	}
	if fi, err := os.Stat(o.Root); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("root %q is not a directory", o.Root)
	}
	h := &harness{opts: o}
	srv := sdkmcp.NewServer(&sdkmcp.Implementation{Name: "ggo-harness", Version: "1.8.0"}, nil)
	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name: "ggo_check", Description: "Run analyzer gate (diff|audit).",
	}, h.toolCheck)
	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name: "ggo_map", Description: "AST/types route, auth, error, and dep map.",
	}, h.toolMap)
	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name: "ggo_delta", Description: "Bidirectional OpenAPI 3.1.0 diff under root.",
	}, h.toolDelta)
	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name: "ggo_run_behavior_test", Description: "Run go test -race -count=1 <target>.",
	}, h.toolTest)
	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name: "ggo_contract_snapshot", Description: "Read root-confined OpenAPI 3.1.0 snapshot.",
	}, h.toolSnapshot)
	sdkmcp.AddTool(srv, &sdkmcp.Tool{
		Name:        "ggo_smoke_call",
		Description: "Call a loopback development service and optionally check its response against a snapshot.",
	}, h.toolSmoke)
	return srv, nil
}

type checkIn struct {
	Mode      string `json:"mode,omitempty"`
	Base      string `json:"base,omitempty"`
	Workspace *bool  `json:"workspace,omitempty"`
}

type mapIn struct {
	Module    string `json:"module,omitempty"`
	Snapshot  string `json:"snapshot,omitempty"`
	Workspace *bool  `json:"workspace,omitempty"`
}

type deltaIn struct {
	Old string `json:"old"`
	New string `json:"new"`
}

type testIn struct {
	Target string `json:"target"`
}

type snapshotIn struct {
	Snapshot string `json:"snapshot"`
}

type deltaOut struct {
	Count     int                     `json:"count"`
	Refused   bool                    `json:"refused"`
	Truncated bool                    `json:"truncated,omitempty"`
	Findings  []contract.DeltaFinding `json:"findings"`
}

type testOut struct {
	Target    string `json:"target"`
	ExitCode  int    `json:"exit_code"`
	Passed    bool   `json:"passed"`
	TimedOut  bool   `json:"timed_out,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Output    string `json:"output"`
}

type snapshotOut struct {
	Source    string              `json:"source"`
	OpenAPI   string              `json:"openapi"`
	Title     string              `json:"title,omitempty"`
	Version   string              `json:"version,omitempty"`
	Stale     bool                `json:"stale"`
	Truncated bool                `json:"truncated,omitempty"`
	Total     int                 `json:"total"`
	Endpoints []contract.Endpoint `json:"endpoints"`
}

func (h *harness) useWorkspace(override *bool) bool {
	if override != nil {
		return *override
	}
	fi, err := os.Stat(filepath.Join(h.opts.Root, "go.work"))
	return err == nil && !fi.IsDir()
}

func (h *harness) toolCheck(
	_ context.Context,
	_ *sdkmcp.CallToolRequest,
	in checkIn,
) (*sdkmcp.CallToolResult, analyzer.Report, error) {
	in.Mode = cmp.Or(in.Mode, analyzer.ModeDiff)
	if in.Mode != analyzer.ModeDiff && in.Mode != analyzer.ModeAudit {
		return nil, analyzer.Report{}, errors.New("mode must be diff|audit")
	}
	rep, err := analyzer.Run(analyzer.Options{
		Root: h.opts.Root, Mode: in.Mode, DiffBase: cmp.Or(in.Base, "HEAD"),
		Workspace: h.useWorkspace(in.Workspace), MaxItems: 50, Now: time.Now(),
	})
	if err != nil {
		return nil, analyzer.Report{}, err
	}
	trimSlice(&rep.Violations, &rep.Truncated, &rep, h.opts.MaxChars)
	trimSlice(&rep.PruneHints, &rep.Truncated, &rep, h.opts.MaxChars)
	if err := ensureFits(&rep, h.opts.MaxChars, "check report"); err != nil {
		return nil, analyzer.Report{}, err
	}
	return nil, rep, nil
}

func (h *harness) toolMap(
	_ context.Context,
	_ *sdkmcp.CallToolRequest,
	in mapIn,
) (*sdkmcp.CallToolResult, contract.MapReport, error) {
	rep, err := contract.Map(h.opts.Root, in.Module, in.Snapshot, h.opts.Root, h.useWorkspace(in.Workspace))
	if err != nil {
		return nil, contract.MapReport{}, err
	}
	trimMap(&rep.Dependencies, &rep.Truncated, &rep, h.opts.MaxChars)
	if rep.Reconciliation != nil {
		trimSlice(&rep.Reconciliation.MissingInSnapshot, &rep.Truncated, &rep, h.opts.MaxChars)
		trimSlice(&rep.Reconciliation.MissingInCode, &rep.Truncated, &rep, h.opts.MaxChars)
	}
	trimSlice(&rep.Endpoints, &rep.Truncated, &rep, h.opts.MaxChars)
	if err := ensureFits(&rep, h.opts.MaxChars, "map report"); err != nil {
		return nil, contract.MapReport{}, err
	}
	return nil, rep, nil
}

func (h *harness) toolDelta(
	_ context.Context,
	_ *sdkmcp.CallToolRequest,
	in deltaIn,
) (*sdkmcp.CallToolResult, deltaOut, error) {
	fs, err := contract.Diff(in.Old, in.New, h.opts.Root)
	if err != nil && !errors.Is(err, contract.ErrInputProblem) {
		return nil, deltaOut{}, err
	}
	out := deltaOut{Count: len(fs), Refused: errors.Is(err, contract.ErrInputProblem), Findings: fs}
	trimSlice(&out.Findings, &out.Truncated, &out, h.opts.MaxChars)
	if err := ensureFits(&out, h.opts.MaxChars, "delta report"); err != nil {
		return nil, deltaOut{}, err
	}
	return nil, out, nil
}

var validTestTarget = regexp.MustCompile(`^\.(/[a-zA-Z0-9._-]+)*(/\.\.\.)?$`)

func isValidTestTarget(target string) bool {
	if !validTestTarget.MatchString(target) {
		return false
	}
	parts := strings.Split(target, "/")
	for i, p := range parts[1:] {
		hasDots := strings.Contains(p, "...")
		if p == "." || p == ".." || strings.HasPrefix(p, "-") || (hasDots && (p != "..." || i != len(parts)-2)) {
			return false
		}
	}
	return true
}

func privateCache(info fs.FileInfo, uid int) bool {
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(stat.Uid) == uid && info.Mode().IsDir() &&
		info.Mode()&fs.ModeSymlink == 0 && info.Mode().Perm() == 0700
}

func userGoCacheDir() (string, error) {
	base, err := os.UserCacheDir()
	dir := filepath.Join(base, "ggo-mcp-gocache")
	if err != nil {
		dir = filepath.Join(os.TempDir(), fmt.Sprintf("ggo-mcp-gocache-%d", os.Getuid()))
	}
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if err = os.MkdirAll(filepath.Dir(dir), 0700); err != nil {
			return "", err
		}
		if err = os.Mkdir(dir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", err
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return "", err
	}
	if !privateCache(info, os.Getuid()) {
		return "", fmt.Errorf("GOCACHE %q must be a user-owned directory with mode 0700", dir)
	}
	return dir, nil
}

func (h *harness) toolTest(
	ctx context.Context,
	_ *sdkmcp.CallToolRequest,
	in testIn,
) (*sdkmcp.CallToolResult, testOut, error) {
	if !isValidTestTarget(in.Target) {
		return nil, testOut{}, errors.New("target must be a module-relative pattern")
	}
	tctx, cancel := context.WithTimeout(ctx, time.Duration(h.opts.TestTimeout)*time.Second)
	defer cancel()
	// Do NOT pass "--" before target: `go test` stops package parsing at "--" and tests ".".
	cmd := exec.CommandContext(tctx, "go", "test", "-race", "-count=1", in.Target)
	cmd.Dir, cmd.WaitDelay = h.opts.Root, 2*time.Second
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	if os.Getenv("GOCACHE") == "" {
		cache, err := userGoCacheDir()
		if err != nil {
			return nil, testOut{}, fmt.Errorf("configure GOCACHE: %w", err)
		}
		cmd.Env = append(os.Environ(), "GOCACHE="+cache)
	}
	raw, err := cmd.CombinedOutput()
	out := testOut{Target: in.Target, Passed: err == nil, Output: string(raw)}
	if tctx.Err() == context.DeadlineExceeded {
		out.TimedOut, out.ExitCode = true, -1
	} else if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		out.ExitCode = ee.ExitCode()
	} else if err != nil {
		out.ExitCode, out.Output = -1, out.Output+"\n"+err.Error()
	}
	for len(out.Output) > 0 {
		if b, merr := json.Marshal(out); merr == nil && len(b) <= h.opts.MaxChars {
			break
		}
		out.Output, out.Truncated = trimUTF8(out.Output, min(len(out.Output)/2, h.opts.MaxChars)), true
	}
	if err := ensureFits(&out, h.opts.MaxChars, "test report"); err != nil {
		return nil, testOut{}, err
	}
	if !out.Passed {
		b, _ := json.Marshal(out)
		res := &sdkmcp.CallToolResult{
			IsError: true,
			Content: []sdkmcp.Content{&sdkmcp.TextContent{Text: string(b)}},
		}
		return res, out, nil
	}
	return nil, out, nil
}

func (h *harness) toolSnapshot(
	_ context.Context,
	_ *sdkmcp.CallToolRequest,
	in snapshotIn,
) (*sdkmcp.CallToolResult, snapshotOut, error) {
	doc, eps, fi, err := contract.Load(in.Snapshot, contract.LoadOptions{Root: h.opts.Root, AllowIncompleteAuth: true})
	if err != nil {
		return nil, snapshotOut{}, err
	}
	out := snapshotOut{
		Source: in.Snapshot, OpenAPI: doc.OpenAPI, Title: doc.Info.Title,
		Version: doc.Info.Version, Total: len(eps), Endpoints: eps,
	}
	_ = filepath.WalkDir(h.opts.Root, func(path string, d fs.DirEntry, werr error) error {
		if werr == nil && d != nil {
			skipDirs := []string{".git", "testdata", ".gomodcache", ".gocache", "node_modules"}
			if d.IsDir() && slices.Contains(skipDirs, d.Name()) {
				return filepath.SkipDir
			}
			if !d.IsDir() && strings.HasSuffix(path, ".go") {
				if info, ie := d.Info(); ie == nil && info.ModTime().After(fi.ModTime()) {
					out.Stale = true
					return filepath.SkipAll
				}
			}
		}
		return nil
	})
	trimSlice(&out.Endpoints, &out.Truncated, &out, h.opts.MaxChars)
	if err := ensureFits(&out, h.opts.MaxChars, "snapshot report"); err != nil {
		return nil, snapshotOut{}, err
	}
	return nil, out, nil
}

func trimUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	n := maxBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func trimSlice[T any](items *[]T, truncated *bool, doc any, maxChars int) {
	for maxChars > 0 && len(*items) > 0 {
		if b, err := json.Marshal(doc); err == nil && len(b) <= maxChars {
			return
		}
		*truncated = true
		*items = (*items)[:len(*items)/2]
	}
}

func trimMap[V any](m *map[string]V, truncated *bool, doc any, maxChars int) {
	if maxChars <= 0 || len(*m) == 0 {
		return
	}
	keys := slices.Sorted(maps.Keys(*m))
	for i := len(keys) - 1; i >= 0; i-- {
		if b, err := json.Marshal(doc); err == nil && len(b) <= maxChars {
			return
		}
		*truncated = true
		delete(*m, keys[i])
	}
}

func ensureFits(doc any, maxChars int, label string) error {
	b, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	if maxChars > 0 && len(b) > maxChars {
		return fmt.Errorf("max-chars too small for %s", label)
	}
	return nil
}
