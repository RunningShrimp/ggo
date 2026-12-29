package analyzer

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"go/ast"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/passes/inspect"
	"golang.org/x/tools/go/packages"
)

const (
	// ModeAudit scans every package regardless of git status.
	ModeAudit = "audit"
	// ModeDiff restricts non-compile diagnostics to changed files or impacted modules.
	ModeDiff = "diff"
)

// Options configures a single Run invocation.
type Options struct {
	Workspace                        bool
	Root, Mode, DiffBase, ConfigPath string
	MaxItems                         int
	Now                              time.Time
}

// Run executes the configured analyzer rules and returns the aggregated Report.
func Run(opt Options) (Report, error) {
	opt.Root, opt.Mode = cmp.Or(opt.Root, "."), cmp.Or(opt.Mode, ModeDiff)
	if opt.Mode != ModeAudit && opt.Mode != ModeDiff {
		return Report{}, fmt.Errorf("mode must be diff|audit, got %q", opt.Mode)
	}
	if opt.MaxItems <= 0 {
		opt.MaxItems = 50
	}
	if opt.Now.IsZero() {
		opt.Now = time.Now()
	}
	work, modules, err := workspace(opt)
	if err != nil {
		return Report{}, err
	}
	vs := []Violation{}
	var hints, staleFPs []string
	for _, m := range modules {
		res, err := runModule(opt, m.Dir, work)
		if err != nil {
			return Report{}, err
		}
		for i := range res.violations {
			res.violations[i].Module = m.Path
		}
		vs = append(vs, res.violations...)
		hints = append(hints, res.pruneHints...)
		staleFPs = append(staleFPs, res.staleFingerprints...)
	}
	slices.SortStableFunc(vs, func(a, b Violation) int {
		return cmp.Or(
			cmp.Compare(a.Module, b.Module),
			cmp.Compare(a.Path, b.Path),
			cmp.Compare(a.Line, b.Line),
			cmp.Compare(a.Rule, b.Rule),
		)
	})
	failed := slices.ContainsFunc(vs, func(v Violation) bool { return Severity(v.Severity).Failing() })
	rep := Report{
		Tool: toolName, Mode: opt.Mode, Total: len(vs),
		PruneHints: hints, StaleFingerprints: staleFPs, Passed: !failed,
	}
	if len(vs) > opt.MaxItems {
		rep.Truncated, vs = true, vs[:opt.MaxItems]
	}
	rep.Violations = vs
	return rep, nil
}

func runModule(opt Options, rootAbs, work string) (baselineResult, error) {
	cfg, cfgDir, err := projectConfig(rootAbs, opt.ConfigPath)
	if err != nil {
		return baselineResult{}, err
	}
	var changed map[string]bool
	if opt.Mode == ModeDiff && !opt.Workspace {
		if changed, err = ChangedFiles(rootAbs, opt.DiffBase); err != nil {
			return baselineResult{}, fmt.Errorf("diff mode needs a git work tree: %w", err)
		}
	}
	all, enclosing, err := analyzePackages(rootAbs, cfg, work)
	if err != nil {
		return baselineResult{}, err
	}
	base, err := LoadBaseline(cfgDir, cfg.BaselinePath)
	if err != nil {
		return baselineResult{}, err
	}
	res, err := applyBaseline(all, base, enclosing, opt.Now)
	if err == nil && changed != nil {
		res.violations = slices.DeleteFunc(res.violations, func(v Violation) bool {
			return v.Rule != "GOCOMPILE" && !changed[v.Path]
		})
	}
	return res, err
}

func analyzePackages(root string, cfg Config, work string) ([]Violation, map[string]string, error) {
	env := os.Environ()
	if work != "" {
		env = append(env, "GOWORK="+work)
	}
	pkgs, err := packages.Load(&packages.Config{
		Dir: root, Tests: true, Env: env,
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes |
			packages.NeedTypesInfo | packages.NeedDeps | packages.NeedImports | packages.NeedModule,
	}, "./...")
	if err != nil {
		return nil, nil, err
	}
	var out []Violation
	enclosing, seenErrs, hasProd := map[string]string{}, map[string]bool{}, map[string]bool{}
	for _, p := range pkgs {
		if p.ID == p.PkgPath {
			hasProd[p.PkgPath] = true
		}
		for _, e := range p.Errors {
			if k := e.Pos + "|" + e.Msg; !seenErrs[k] {
				seenErrs[k] = true
				pos, line, col := splitErrPos(e.Pos)
				rel := relTo(root, pos)
				out = append(out, Violation{
					Rule: "GOCOMPILE", Severity: string(SevError), Path: rel, Line: line, Column: col,
					Reason: e.Msg, Context: lineSnippet(sourcePath(root, rel), line),
					SuggestedFix: "Fix compile error first.",
				})
			}
		}
	}
	rules := cfg.analyzers()
	for _, p := range pkgs {
		if p.Types == nil || p.TypesInfo == nil || (p.Name == "main" && strings.HasSuffix(p.PkgPath, ".test")) {
			continue
		}
		isTestVar := p.ID != p.PkgPath
		var files, prodOnly []*ast.File
		for _, f := range p.Syntax {
			isTest := strings.HasSuffix(p.Fset.Position(f.Pos()).Filename, "_test.go")
			if !isTest && (!isTestVar || !hasProd[p.PkgPath]) {
				files, prodOnly = append(files, f), append(prodOnly, f)
			} else if isTest && isTestVar {
				files = append(files, f)
			}
		}
		var inspFiles, inspProd any
		runInsp := func(fs []*ast.File) (any, error) {
			return inspect.Analyzer.Run(&analysis.Pass{
				Fset: p.Fset, Files: fs, Pkg: p.Types, TypesInfo: p.TypesInfo,
			})
		}
		if len(files) > 0 {
			inspFiles, err = runInsp(files)
			if err != nil {
				return nil, nil, fmt.Errorf("inspect %s: %w", p.PkgPath, err)
			}
		}
		inspProd = inspFiles
		if isTestVar && len(prodOnly) > 0 && len(prodOnly) != len(files) {
			inspProd, err = runInsp(prodOnly)
			if err != nil {
				return nil, nil, fmt.Errorf("inspect %s: %w", p.PkgPath, err)
			}
		}
		for _, a := range rules {
			sev := cfg.Rules[a.Name]
			target, inspRes := files, inspFiles
			if isTestVar && a.Name != "GGO003" {
				target, inspRes = prodOnly, inspProd
			}
			if sev == SevOff || sev == "" || len(target) == 0 {
				continue
			}
			pass := &analysis.Pass{
				Analyzer: a, Fset: p.Fset, Files: target, Pkg: p.Types, TypesInfo: p.TypesInfo,
				ResultOf: map[*analysis.Analyzer]any{inspect.Analyzer: inspRes},
			}
			if p.Module != nil {
				pass.Module = &analysis.Module{Path: p.Module.Path}
			}
			var diags []analysis.Diagnostic
			pass.Report = func(d analysis.Diagnostic) { diags = append(diags, d) }
			if _, err := a.Run(pass); err != nil {
				return nil, nil, fmt.Errorf("%s %s: %w", a.Name, p.PkgPath, err)
			}
			for _, d := range diags {
				pos := p.Fset.Position(d.Pos)
				rel := relTo(root, pos.Filename)
				v := Violation{
					Rule: a.Name, Severity: string(sev), Path: rel, Line: pos.Line, Column: pos.Column,
					Reason: d.Message, Context: lineSnippet(sourcePath(root, rel), pos.Line),
					SuggestedFix: ruleFixFor(a.Name),
				}
				out, enclosing[keyFor(v)] = append(out, v), enclosingFuncName(pass, d.Pos)
			}
		}
	}
	return out, enclosing, nil
}

func splitErrPos(s string) (string, int, int) {
	i := strings.LastIndexByte(s, ':')
	if i < 0 {
		return s, 0, 0
	}
	c, err := strconv.Atoi(s[i+1:])
	if err != nil {
		return s[:i], 0, 0
	}
	if j := strings.LastIndexByte(s[:i], ':'); j >= 0 {
		if l, err2 := strconv.Atoi(s[j+1 : i]); err2 == nil {
			return s[:j], l, c
		}
	}
	return s[:i], c, 0
}

func sourcePath(root, rel string) string {
	if rel == "" || filepath.IsAbs(rel) {
		return rel
	}
	return filepath.Join(root, rel)
}

func relTo(root, p string) string {
	if r, err := filepath.Rel(root, p); p != "" && err == nil && !strings.HasPrefix(r, "..") {
		return filepath.ToSlash(r)
	}
	return p
}

// ChangedFiles returns slash-separated repository-relative paths modified since base or untracked.
func ChangedFiles(root, base string) (map[string]bool, error) {
	if base = cmp.Or(strings.TrimSpace(base), "HEAD"); strings.HasPrefix(base, "-") {
		return nil, fmt.Errorf("invalid diff base %q: must not start with '-'", base)
	}
	changed := map[string]bool{}
	for _, args := range [][]string{
		{"diff", "-z", "--relative", "--name-only", "--no-renames", base, "--"},
		{"ls-files", "-z", "--others", "--exclude-standard"},
	} {
		out, err := exec.Command("git", append([]string{"-C", root, "-c", "core.quotepath=false"}, args...)...).Output()
		if err != nil {
			if ee, ok := errors.AsType[*exec.ExitError](err); ok && ee.ExitCode() == 128 {
				return nil, fmt.Errorf("not a git repository (or no %s ref)", base)
			}
			return nil, err
		}
		for raw := range bytes.SplitSeq(out, []byte{0}) {
			if len(raw) > 0 {
				changed[filepath.ToSlash(string(raw))] = true
			}
		}
	}
	return changed, nil
}
