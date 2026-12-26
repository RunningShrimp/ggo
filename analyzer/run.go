package analyzer

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/packages"
)

// Modes of `ggo check`.
const (
	ModeAudit = "audit"
	ModeDiff  = "diff"
)

// Options parameterize one analyzer run.
type Options struct {
	Root       string // working directory of the target project
	Mode       string // audit | diff
	DiffBase   string // git ref for diff mode (default "HEAD")
	MaxItems   int    // violation cap (default 50, CLI --max-items)
	Now        time.Time
	ConfigPath string // ggo.yaml override
}

// Run executes the configured rules over the package graph below opt.Root
// and returns the gate report. Diff mode intersects violations with the
// changed-file set and applies the baseline; audit mode applies the baseline
// only (audit reports debt, diff enforces zero new drift).
func Run(opt Options) (Report, error) {
	if opt.Root == "" {
		opt.Root = "."
	}
	if opt.Mode == "" {
		opt.Mode = ModeDiff
	}
	if opt.Mode != ModeAudit && opt.Mode != ModeDiff {
		return Report{}, fmt.Errorf("mode must be diff|audit, got %q", opt.Mode)
	}
	if opt.MaxItems <= 0 {
		opt.MaxItems = 50
	}
	if opt.Now.IsZero() {
		opt.Now = time.Now()
	}
	rootAbs, err := filepath.Abs(opt.Root)
	if err != nil {
		return Report{}, err
	}

	cfg, err := projectConfig(rootAbs, opt.ConfigPath)
	if err != nil {
		return Report{}, err
	}

	var changed map[string]bool
	if opt.Mode == ModeDiff {
		changed, err = ChangedFiles(rootAbs, opt.DiffBase)
		if err != nil {
			return Report{}, fmt.Errorf("diff mode needs a git work tree: %w", err)
		}
	}

	all, enclosing, err := analyzePackages(rootAbs, cfg)
	if err != nil {
		return Report{}, err
	}

	base, err := LoadBaseline(rootAbs, cfg.BaselinePath)
	if err != nil {
		return Report{}, err
	}
	res, err := applyBaseline(all, base, enclosing, opt.Now)
	if err != nil {
		return Report{}, err
	}
	violations := res.violations
	if opt.Mode == ModeDiff {
		filtered := violations[:0]
		for _, v := range violations {
			if v.Rule == "GOCOMPILE" || changed[v.Path] {
				filtered = append(filtered, v)
			}
		}
		violations = filtered
	}

	sort.SliceStable(violations, func(i, j int) bool {
		a, b := violations[i], violations[j]
		if a.Path != b.Path {
			return a.Path < b.Path
		}
		if a.Line != b.Line {
			return a.Line < b.Line
		}
		return a.Rule < b.Rule
	})

	rep := Report{
		Tool:       toolName,
		Mode:       opt.Mode,
		Passed:     true, // flipped below when a failing-severity violation survives
		Total:      len(violations),
		PruneHints: res.pruneHints,
	}
	for _, v := range violations {
		if Severity(v.Severity).Failing() {
			rep.Passed = false
			break
		}
	}
	// The output limit must never change the gate verdict.
	if len(violations) > opt.MaxItems {
		rep.Truncated = true
		violations = violations[:opt.MaxItems]
	}
	rep.Violations = violations
	return rep, nil
}

// analyzePackages loads ./... under root with full syntax + type info and
// executes every configured rule. It returns the violations and a table
// mapping "path:line" to the enclosing function name (baseline fingerprints).
func analyzePackages(root string, cfg Config) ([]Violation, map[string]string, error) {
	conf := &packages.Config{
		Dir:   root,
		Mode:  packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedDeps | packages.NeedImports | packages.NeedModule,
		Tests: false,
		Env:   os.Environ(),
	}
	pkgs, err := packages.Load(conf, "./...")
	if err != nil {
		return nil, nil, err
	}

	var out []Violation
	enclosing := map[string]string{}

	// Surface load errors as compile violations first — a broken build must
	// not be masked by rule results.
	for _, p := range pkgs {
		for _, e := range p.Errors {
			pos, line, col := splitErrPos(e.Pos)
			out = append(out, Violation{
				Rule:         "GOCOMPILE",
				Severity:     string(SevError),
				Path:         relTo(root, pos),
				Line:         line,
				Column:       col,
				Reason:       e.Msg,
				Context:      lineSnippet(filepath.Join(root, relTo(root, pos)), line),
				SuggestedFix: "Fix the compile error first; rules run on a type-checked tree.",
			})
		}
	}

	rules := cfg.analyzers()
	for _, p := range pkgs {
		for _, a := range rules {
			sev, ok := cfg.Rules[a.Name]
			if !ok || sev == SevOff {
				continue
			}
			runAnalyzerOn(a, root, sev, p, &out, enclosing)
		}
	}

	// V-3（2026-12-13 裁决）：GGO003 额外覆盖模块内 _test.go。第二遍以
	// Tests:true 加载测试变体，只运行 GGO003 且只看 _test.go 文件——生产
	// 文件的违规已在第一遍报告，其余规则的作用域保持不变。
	ggo003 := cfg.moduleStateRule()
	ggo003Sev, runTests := cfg.Rules[ggo003.Name]
	if runTests && ggo003Sev != SevOff {
		tconf := *conf
		tconf.Tests = true
		tpkgs, err := packages.Load(&tconf, "./...")
		if err != nil {
			return nil, nil, err
		}
		for _, p := range tpkgs {
			for _, e := range p.Errors {
				pos, line, col := splitErrPos(e.Pos)
				if !strings.HasSuffix(pos, "_test.go") {
					continue // production-file compile errors were reported in the first pass
				}
				out = append(out, Violation{
					Rule:         "GOCOMPILE",
					Severity:     string(SevError),
					Path:         relTo(root, pos),
					Line:         line,
					Column:       col,
					Reason:       e.Msg,
					Context:      lineSnippet(filepath.Join(root, relTo(root, pos)), line),
					SuggestedFix: "Fix the compile error first; rules run on a type-checked tree.",
				})
			}
			if p.ID == p.PkgPath {
				continue // non-test variant; already covered by the first pass
			}
			var testFiles []*ast.File
			for _, f := range p.Syntax {
				if strings.HasSuffix(p.Fset.Position(f.Pos()).Filename, "_test.go") {
					testFiles = append(testFiles, f)
				}
			}
			if len(testFiles) == 0 {
				continue
			}
			runAnalyzerOnFiles(ggo003, root, ggo003Sev, p, testFiles, &out, enclosing)
		}
	}
	return out, enclosing, nil
}

// runAnalyzerOn executes one analyzer over one package with a proper
// *analysis.Pass and converts diagnostics. It is the actual workhorse;
// analyzePackages loops over it.
func runAnalyzerOn(a *analysis.Analyzer, root string, sev Severity, p *packages.Package, out *[]Violation, enclosing map[string]string) {
	runAnalyzerOnFiles(a, root, sev, p, p.Syntax, out, enclosing)
}

// runAnalyzerOnFiles is runAnalyzerOn restricted to an explicit file set; the
// second (Tests:true) pass uses it to keep GGO003 on _test.go files only.
func runAnalyzerOnFiles(a *analysis.Analyzer, root string, sev Severity, p *packages.Package, files []*ast.File, out *[]Violation, enclosing map[string]string) {
	pass := &analysis.Pass{
		Analyzer:  a,
		Fset:      p.Fset,
		Files:     files,
		Pkg:       p.Types,
		TypesInfo: p.TypesInfo,
		Report:    func(d analysis.Diagnostic) {}, // replaced below
	}
	if p.Module != nil {
		pass.Module = &analysis.Module{Path: p.Module.Path}
	}
	var diags []analysis.Diagnostic
	pass.Report = func(d analysis.Diagnostic) { diags = append(diags, d) }
	_, _ = a.Run(pass)

	for _, d := range diags {
		pos := p.Fset.Position(d.Pos)
		rel := relTo(root, pos.Filename)
		line := pos.Line
		v := Violation{
			Rule:         a.Name,
			Severity:     string(sev),
			Path:         rel,
			Line:         line,
			Column:       pos.Column,
			Reason:       d.Message,
			Context:      lineSnippet(filepath.Join(root, rel), line),
			SuggestedFix: ruleFix[a.Name],
		}
		*out = append(*out, v)
		enclosing[keyFor(v)] = enclosingFuncAt(pass, d.Pos)
	}
}

// enclosingFuncAt wraps enclosingFuncName for a bare position.
func enclosingFuncAt(pass *analysis.Pass, pos token.Pos) string {
	return enclosingFuncName(pass, pos)
}

func splitErrPos(s string) (path string, line, col int) {
	// go/packages error positions look like "file:line:col" (col optional).
	parts := strings.Split(s, ":")
	if len(parts) >= 3 {
		if n, err := strconv.Atoi(parts[len(parts)-2]); err == nil {
			line = n
		}
		if n, err := strconv.Atoi(parts[len(parts)-1]); err == nil {
			col = n
		}
		return strings.Join(parts[:len(parts)-2], ":"), line, col
	}
	if len(parts) >= 2 {
		if n, err := strconv.Atoi(parts[len(parts)-1]); err == nil {
			line = n
		}
		return strings.Join(parts[:len(parts)-1], ":"), line, 0
	}
	return s, 0, 0
}

func relTo(root, path string) string {
	if path == "" {
		return ""
	}
	if r, err := filepath.Rel(root, path); err == nil && !strings.HasPrefix(r, "..") {
		return filepath.ToSlash(r)
	}
	return path
}

// ChangedFiles returns the workspace-relative set of files touched versus
// base (default HEAD): modified/added/copied/renamed tracked files plus
// untracked-but-not-ignored files. Exit code 128 ("not a git repo") becomes
// an error so diff mode fails loudly instead of silently auditing.
func ChangedFiles(root, base string) (map[string]bool, error) {
	base = strings.TrimSpace(base)
	if base == "" {
		base = "HEAD"
	}
	if strings.HasPrefix(base, "-") {
		return nil, fmt.Errorf("invalid diff base %q: must not start with '-'", base)
	}
	changed := map[string]bool{}
	collect := func(args ...string) error {
		cmd := exec.Command("git", append([]string{"-C", root, "-c", "core.quotepath=false"}, args...)...)
		out, err := cmd.Output()
		if err != nil {
			var ee *exec.ExitError
			if errors.As(err, &ee) && ee.ExitCode() == 128 {
				return fmt.Errorf("not a git repository (or no %s ref): run inside the repo", base)
			}
			return err
		}
		for _, line := range strings.Split(string(out), "\n") {
			if line = strings.TrimSpace(line); line != "" {
				changed[filepath.ToSlash(line)] = true
			}
		}
		return nil
	}
	if err := collect("diff", "--relative", "--name-only", "--diff-filter=ACMR", base, "--"); err != nil {
		return nil, err
	}
	if err := collect("ls-files", "--others", "--exclude-standard"); err != nil {
		return nil, err
	}
	return changed, nil
}
