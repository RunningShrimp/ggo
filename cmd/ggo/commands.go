package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"github.com/RunningShrimp/ggo/cmd/ggo/internal/contract"
)

//go:embed templates
var scaffoldFS embed.FS

var (
	moduleNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	appNameRe    = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9._-]*$`)
)

type scaffoldData struct{ AppName, Module, CoreReplace, Name, Pascal, Upper string }

func cmdNew(args []string) int {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return failMsg("ggo new", errors.New("usage: ggo new <app> [--module=MOD] [--core-replace=DIR]"))
	}
	target := args[0]
	appName := filepath.Base(filepath.Clean(target))
	fs := newFlags("ggo new")
	mod, core := fs.String("module", "example.com/"+appName, "module path"), fs.String("core-replace", "", "local core replace")
	if fs.Parse(args[1:]) != nil || fs.NArg() > 0 {
		return 2
	}
	if !appNameRe.MatchString(appName) {
		return failMsg("ggo new", fmt.Errorf("invalid app name %q", appName))
	}
	if ents, err := os.ReadDir(target); err == nil && len(ents) > 0 {
		return failMsg("ggo new", fmt.Errorf("directory %q is not empty", target))
	}
	data := scaffoldData{AppName: appName, Module: *mod, CoreReplace: *core, Name: "order", Pascal: "Order", Upper: "ORDER"}
	if err := renderFiles(target, map[string]string{
		"templates/AGENTS.md.tmpl": "AGENTS.md", "templates/ggo.json.tmpl": "ggo.json",
		"templates/Makefile.tmpl": "Makefile", "templates/go.mod.tmpl": "go.mod", "templates/main.go.tmpl": "cmd/server/main.go",
	}, data); err != nil {
		return failMsg("ggo new", err)
	}
	if err := renderModule(target, *mod, "order"); err != nil {
		return failMsg("ggo new", err)
	}
	fmt.Printf("created %s\n", target)
	return 0
}

func cmdGen(args []string) int {
	if len(args) > 0 && args[0] == "adapter" {
		return cmdAdapter(args[1:])
	}
	if len(args) < 2 || args[0] != "module" || strings.HasPrefix(args[1], "-") {
		return failMsg("ggo gen", errors.New("usage: ggo gen module <name> | adapter <port> <name> [--root=DIR]"))
	}
	name, fs := args[1], newFlags("ggo gen module")
	root := fs.String("root", ".", "project root")
	if fs.Parse(args[2:]) != nil || fs.NArg() > 0 || !moduleNameRe.MatchString(name) {
		return 2
	}
	if _, err := os.Lstat(filepath.Join(*root, "internal", "modules", name)); err == nil {
		return failMsg("ggo gen module", fmt.Errorf("module %q already exists", name))
	}
	raw, err := os.ReadFile(filepath.Join(*root, "go.mod"))
	if err != nil {
		return failMsg("ggo gen module", err)
	}
	mod := ""
	for line := range strings.Lines(string(raw)) {
		if m, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			mod = strings.TrimSpace(m)
			break
		}
	}
	if mod == "" {
		return failMsg("ggo gen module", errors.New("module directive not found"))
	}
	if err := renderModule(*root, mod, name); err != nil {
		return failMsg("ggo gen module", err)
	}
	fmt.Printf("generated module %s\n", name)
	return 0
}

func renderModule(root, mod, name string) error {
	parts := strings.Split(name, "_")
	for i, p := range parts {
		if p != "" {
			parts[i] = strings.ToUpper(p[:1]) + p[1:]
		}
	}
	return renderFiles(filepath.Join(root, "internal", "modules", name), map[string]string{
		"templates/module/contract.go.tmpl": "contract/contract.go", "templates/module/domain.go.tmpl": "domain/" + name + ".go",
		"templates/module/service.go.tmpl": "app/service.go", "templates/module/repo.go.tmpl": "adapter/sqlrepo/repo.go",
		"templates/module/routes.go.tmpl": "adapter/httpx/routes.go", "templates/module/routes_test.go.tmpl": "adapter/httpx/routes_test.go",
	}, scaffoldData{Module: mod, Name: name, Pascal: strings.Join(parts, ""), Upper: strings.ToUpper(name)})
}

func renderTemplate(src string, data any) ([]byte, error) {
	raw, err := scaffoldFS.ReadFile(src)
	if err != nil {
		return nil, err
	}
	tmpl, err := template.New(src).Parse(string(raw))
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	err = tmpl.Execute(&buf, data)
	return buf.Bytes(), err
}

func renderFiles(root string, mapping map[string]string, data scaffoldData) error {
	for src, dst := range mapping {
		raw, err := renderTemplate(src, data)
		if err != nil {
			return err
		}
		out := filepath.Join(root, dst)
		if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(out, raw, 0o644); err != nil {
			return err
		}
	}
	return nil
}

func cmdMap(args []string) int {
	fs := newFlags("ggo map")
	root, module, snap := fs.String("root", ".", "root"), fs.String("module", "", "module filter"), fs.String("snapshot", "", "snapshot")
	compact, format := fs.Bool("compact", false, "compact JSON"), fs.String("format", "json", "json|md|text")
	if fs.Parse(args) != nil || fs.NArg() > 0 || !slices.Contains([]string{"json", "md", "text"}, *format) {
		return 2
	}
	var rows []contract.Endpoint
	var out any
	if *snap != "" && !slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--root") || strings.HasPrefix(a, "-root") }) {
		_, eps, _, err := contract.Load(*snap, contract.LoadOptions{RequireDeclaredSchemes: true})
		if err != nil {
			return refuseExport("ggo map", err)
		}
		rows, out = eps, map[string]any{"tool": "ggo-map", "openapi": contract.OpenAPIVersion, "count": len(eps), "endpoints": eps}
	} else {
		rep, err := contract.Map(*root, *module, *snap, "")
		if err != nil {
			return refuseExport("ggo map", err)
		}
		for _, r := range rep.Endpoints {
			rows = append(rows, contract.Endpoint{Method: r.Method, Path: r.Path, Scheme: r.Policy, Perms: r.Perms})
		}
		out = rep
	}
	if *format == "json" {
		return writeJSON(out, *compact)
	}
	if *format == "md" {
		fmt.Println("| Method | Path | Auth |\n| --- | --- | --- |")
	}
	for _, ep := range rows {
		if *format == "md" {
			fmt.Printf("| %s | %s | %s |\n", ep.Method, ep.Path, authSummary(ep))
		} else {
			fmt.Printf("%s %s %s\n", ep.Method, ep.Path, authSummary(ep))
		}
	}
	return 0
}

func cmdDocs(args []string) int {
	if len(args) > 0 && args[0] == "llms" {
		args = args[1:]
	}
	fs := newFlags("ggo docs")
	snap, out := fs.String("snapshot", "", "snapshot"), fs.String("out", "", "output dir")
	if fs.Parse(args) != nil || fs.NArg() > 0 || *snap == "" || *out == "" {
		return 2
	}
	doc, eps, _, err := contract.Load(*snap, contract.LoadOptions{RequireDeclaredSchemes: true})
	if err != nil {
		return refuseExport("ggo docs", err)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n\nAPI version: %s; OpenAPI: %s\n\n## Endpoints\n\n", doc.Info.Title, doc.Info.Version, contract.OpenAPIVersion)
	for _, ep := range eps {
		fmt.Fprintf(&b, "- %s %s — %s\n", ep.Method, ep.Path, authSummary(ep))
	}
	if b.Len() >= 4096 {
		return refuseExport("ggo docs", &contract.Error{Msg: "llms.txt exceeds 4096 bytes"})
	}
	var oas bytes.Buffer
	if err := json.Indent(&oas, doc.Raw, "", "  "); err != nil {
		return refuseExport("ggo docs", err)
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return failMsg("ggo docs", err)
	}
	if err := os.WriteFile(filepath.Join(*out, "openapi.json"), append(oas.Bytes(), '\n'), 0o644); err != nil {
		return failMsg("ggo docs", err)
	}
	if err := os.WriteFile(filepath.Join(*out, "llms.txt"), []byte(b.String()), 0o644); err != nil {
		return failMsg("ggo docs", err)
	}
	fmt.Printf("wrote %s/openapi.json and %s/llms.txt\n", *out, *out)
	return 0
}

func cmdDelta(args []string) int {
	fs := newFlags("ggo delta")
	oldP, newP, format := fs.String("old", "", "old"), fs.String("new", "", "new"), fs.String("format", "text", "text|json")
	if fs.Parse(args) != nil || *oldP == "" || *newP == "" || (*format != "text" && *format != "json") {
		return 2
	}
	findings, err := contract.Diff(*oldP, *newP, "")
	if err != nil && !errors.Is(err, contract.ErrInputProblem) {
		return failMsg("ggo delta", err)
	}
	if *format == "json" {
		if rc := writeJSON(map[string]any{"tool": "ggo-delta", "old": *oldP, "new": *newP, "count": len(findings), "findings": findings, "refused": errors.Is(err, contract.ErrInputProblem)}, false); rc != 0 {
			return rc
		}
	} else if len(findings) == 0 {
		fmt.Println("no contract differences")
	} else {
		for _, f := range findings {
			fmt.Printf("%s %s %s: %s\n", f.Method, f.Path, f.Kind, f.Detail)
		}
	}
	if err != nil || len(findings) > 0 {
		return 1
	}
	return 0
}

func authSummary(ep contract.Endpoint) string {
	if ep.Scheme == "" {
		return "public"
	}
	if len(ep.Perms) == 0 {
		return "auth: " + ep.Scheme
	}
	return "auth: " + ep.Scheme + " [" + strings.Join(ep.Perms, ",") + "]"
}

func refuseExport(cmd string, err error) int {
	fmt.Fprintf(os.Stderr, "%s: %v\n", cmd, err)
	if _, ok := errors.AsType[*contract.Error](err); ok {
		return 1
	}
	return 2
}
