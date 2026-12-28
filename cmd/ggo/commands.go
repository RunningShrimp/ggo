package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/RunningShrimp/ggo/cmd/ggo/internal/contract"
	"github.com/RunningShrimp/ggo/cmd/ggo/internal/weaver"
	"golang.org/x/mod/modfile"
)

//go:embed templates
var scaffoldFS embed.FS

var (
	moduleNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	appNameRe    = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9._-]*$`)
)

type scaffoldData struct{ AppName, Module, CoreReplace, Version, Name, Pascal, Upper string }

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
	data := scaffoldData{AppName: appName, Module: *mod, CoreReplace: *core, Version: "v" + version, Name: "order", Pascal: "Order", Upper: "ORDER"}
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
	mod := modfile.ModulePath(raw)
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
	workspace := fs.Bool("workspace", false, "map go.work service topology")
	root, module, snap := fs.String("root", ".", "root"), fs.String("module", "", "module filter"), fs.String("snapshot", "", "snapshot")
	compact, format := fs.Bool("compact", false, "compact JSON"), fs.String("format", "json", "json|md|text")
	if fs.Parse(args) != nil || fs.NArg() > 0 || !slices.Contains([]string{"json", "md", "text"}, *format) {
		return 2
	}
	var rows []contract.Endpoint
	var out any
	if !*workspace && *snap != "" && !slices.ContainsFunc(args, func(a string) bool { return strings.HasPrefix(a, "--root") || strings.HasPrefix(a, "-root") }) {
		_, eps, _, err := contract.Load(*snap, contract.LoadOptions{RequireDeclaredSchemes: true})
		if err != nil {
			return refuseExport("ggo map", err)
		}
		rows, out = eps, map[string]any{"tool": "ggo-map", "openapi": contract.OpenAPIVersion, "count": len(eps), "endpoints": eps}
	} else {
		rep, err := contract.Map(*root, *module, *snap, "", *workspace)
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
	weaver := fs.Bool("otel-weaver", false, "export an OpenTelemetry Weaver registry")
	check := fs.Bool("weaver-check", false, "validate the exported registry with weaver")
	snap, out := fs.String("snapshot", "", "snapshot"), fs.String("out", "", "output dir")
	if fs.Parse(args) != nil || fs.NArg() > 0 || *snap == "" || *out == "" {
		return 2
	}
	doc, eps, _, err := contract.Load(*snap, contract.LoadOptions{RequireDeclaredSchemes: true})
	if err != nil {
		return refuseExport("ggo docs", err)
	}
	var bin string
	if *check {
		if bin, err = exec.LookPath("weaver"); err != nil {
			return missingTool("text", "ggo docs", "weaver")
		}
	}
	if err = exportDocsTree(*out, doc, eps, *weaver || *check, filepath.Dir(*snap)); err != nil {
		if *weaver || *check {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return failMsg("ggo docs", err)
	}
	if *check {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, "registry", "check", "-r", filepath.Join(*out, "telemetry"))
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err = cmd.Run(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	fmt.Printf("wrote %s/openapi.json and %s/llms.txt\n", *out, *out)
	return 0
}

func sanitizeLine(s string) string {
	return strings.TrimSpace(strings.NewReplacer("\r", " ", "\n", " ").Replace(s))
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) > max {
		return string(r[:max])
	}
	return s
}

func exportDocsTree(dir string, doc *contract.Snapshot, eps []contract.Endpoint, telemetry bool, snapDir string) error {
	if err := os.MkdirAll(dir, 0755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var raw any
	d := json.NewDecoder(bytes.NewReader(doc.Raw))
	d.UseNumber()
	if err = d.Decode(&raw); err != nil {
		return err
	}
	if telemetry {
		data, err := weaver.Registry(raw, eps, snapDir)
		if err != nil {
			return err
		}
		if err = root.MkdirAll("telemetry", 0755); err != nil {
			return err
		}
		if err = errors.Join(replaceFile(root, "telemetry/manifest.yaml", []byte(weaver.Manifest)), replaceFile(root, "telemetry/registry.yaml", data)); err != nil {
			return err
		}
	}
	if err = root.MkdirAll("llms", 0755); err != nil {
		return err
	}
	prefix := regexp.MustCompile(`(?i)^/(?:api/)?(?:v[0-9]+/)?`)
	unsafe := regexp.MustCompile(`[^a-z0-9_-]+`)
	modules, rawNames := map[string][]contract.Endpoint{}, map[string]string{}
	for _, ep := range eps {
		rawName, _, _ := strings.Cut(prefix.ReplaceAllString(ep.Path, ""), "/")
		if tags := doc.Ops[ep.Path][ep.Method].Tags; len(tags) > 0 && tags[0] != "" {
			rawName = tags[0]
		}
		name := truncateRunes(cmp.Or(unsafe.ReplaceAllString(strings.ToLower(rawName), "_"), "root"), 128)
		if prev, taken := rawNames[name]; taken && prev != rawName {
			name = truncateRunes(name, 119) + "_" + fmt.Sprintf("%x", sha256.Sum256([]byte(rawName)))[:8]
		}
		rawNames[name] = rawName
		modules[name] = append(modules[name], ep)
	}
	if lf, lerr := root.Open("llms"); lerr == nil {
		if entries, rerr := lf.ReadDir(-1); rerr == nil {
			for _, e := range entries {
				if !e.IsDir() && strings.HasSuffix(e.Name(), ".txt") {
					if _, keep := modules[strings.TrimSuffix(e.Name(), ".txt")]; !keep {
						_ = root.Remove("llms/" + e.Name())
					}
				}
			}
		}
		_ = lf.Close()
	}
	var full, index strings.Builder
	fmt.Fprintf(&index, "# %s\n\nAPI version %s · OpenAPI %s\n\n", truncateRunes(sanitizeLine(doc.Info.Title), 128), truncateRunes(sanitizeLine(doc.Info.Version), 64), sanitizeLine(doc.OpenAPI))
	full.WriteString(index.String())
	manifest := []map[string]any{}
	truncated := false
	for i, name := range slices.Sorted(maps.Keys(modules)) {
		var body strings.Builder
		rows, public := modules[name], 0
		for _, ep := range rows {
			if ep.Scheme == "" {
				public++
			}
			fmt.Fprintf(&body, "- %s %s — %s\n", sanitizeLine(ep.Method), sanitizeLine(ep.Path), sanitizeLine(authSummary(ep)))
			op := doc.Ops[ep.Path][ep.Method]
			for _, p := range op.Parameters {
				fmt.Fprintf(&body, "  - %s %s required=%t\n", sanitizeLine(p.In), sanitizeLine(p.Name), p.Required)
			}
			for _, code := range slices.Sorted(maps.Keys(op.Responses)) {
				var res struct {
					Codes []string `json:"x-error-codes"`
				}
				if err = json.Unmarshal(op.Responses[code], &res); err != nil {
					return err
				}
				for ci, c := range res.Codes {
					res.Codes[ci] = sanitizeLine(c)
				}
				slices.Sort(res.Codes)
				fmt.Fprintf(&body, "  - HTTP %s %s\n", sanitizeLine(code), strings.Join(res.Codes, ", "))
			}
		}
		file := "llms/" + name + ".txt"
		data := []byte(body.String())
		if err = replaceFile(root, file, data); err != nil {
			return err
		}
		fmt.Fprintf(&full, "## %s\n\n%s\n", name, data)
		manifest = append(manifest, map[string]any{"module": name, "file": file, "count": len(rows), "sha256": fmt.Sprintf("%x", sha256.Sum256(data))})
		line := fmt.Sprintf("- [%s](%s): %d endpoints (%d public, %d auth)\n", name, file, len(rows), public, len(rows)-public)
		if len(eps) <= 2 {
			line += body.String()
		}
		if !truncated {
			if index.Len()+len(line) > 4020 {
				fmt.Fprintf(&index, "... (+%d more modules in llms/_index.json)\n", len(modules)-i)
				truncated = true
			} else {
				index.WriteString(line)
			}
		}
	}
	for file, v := range map[string]any{"openapi.json": raw, "llms/_index.json": manifest} {
		b, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return err
		}
		if err = replaceFile(root, file, append(b, '\n')); err != nil {
			return err
		}
	}
	return errors.Join(replaceFile(root, "llms-full.txt", []byte(full.String())), replaceFile(root, "llms.txt", []byte(index.String())))
}

func cmdDelta(args []string) int {
	fs := newFlags("ggo delta")
	kind := fs.String("kind", "openapi", "openapi|proto|asyncapi")
	oldP, newP, format := fs.String("old", "", "old"), fs.String("new", "", "new"), fs.String("format", "text", "text|json")
	if fs.Parse(args) != nil || fs.NArg() != 0 || *oldP == "" || *newP == "" || (*format != "text" && *format != "json") {
		return 2
	}
	diff := map[string]func(string, string, string) ([]contract.DeltaFinding, error){
		"openapi": contract.Diff, "asyncapi": contract.DiffAsyncAPI, "proto": contract.DiffProto,
	}[*kind]
	if diff == nil {
		return 2
	}
	findings, err := diff(*oldP, *newP, "")
	if errors.Is(err, exec.ErrNotFound) {
		return missingTool(*format, "ggo-delta", "buf")
	}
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
