package main

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"go/format"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

const framework = "github.com/RunningShrimp/ggo/"

func cmdAdd(args []string) int {
	fs := newFlags("ggo add")
	dir, dry := fs.String("root", ".", "module root"), fs.Bool("dry-run", false, "preview changes")
	if len(args) == 0 || fs.Parse(args[1:]) != nil || fs.NArg() != 0 {
		return failMsg("ggo add", errors.New("usage: ggo add <contrib> [--root=DIR] [--dry-run]"))
	}
	catalog, err := scaffoldFS.ReadFile("templates/adapter/CATALOG.md")
	if err != nil {
		return failMsg("ggo add", err)
	}
	for line := range strings.Lines(string(catalog)) {
		fields := strings.Split(line, "|")
		if len(fields) == 6 &&
			strings.HasPrefix(strings.TrimSpace(fields[2]), "adapter.") &&
			strings.TrimSpace(fields[1]) == args[0] {
			root, err := os.OpenRoot(*dir)
			if err != nil {
				return failMsg("ggo add", err)
			}
			defer root.Close()
			if err = addAdapter(root, args[0], *dry); err != nil {
				return failMsg("ggo add", err)
			}
			before := strings.TrimSpace(fields[4])
			ctor := strings.TrimSpace(fields[2])
			suite := strings.TrimSpace(fields[3])
			imports := fmt.Sprintf("import adapter %q\nimport %q\n", framework+"contrib/"+args[0], framework+"core/host")
			if strings.Contains(ctor+suite+before, "contract.") {
				imports += fmt.Sprintf("import %q\n", framework+"core/contract")
			}
			if strings.Contains(ctor+suite+before, "httpx.") {
				imports += fmt.Sprintf("import %q\n", framework+"core/httpx")
			}
			fmt.Printf(
				"// main.go — supply your application settings and handlers\n"+
					"%s\ndep, err := %s\nif err != nil { return err }\n"+
					"%s\nh, err := host.New(host.WithSuite(%s))\nif err != nil { return err }\nreturn h.Run(ctx)\n",
				imports, ctor, before, suite,
			)
			return 0
		}
	}
	return failMsg("ggo add", fmt.Errorf("%q not in contrib/CATALOG.md", args[0]))
}

func releaseVersion(root *os.Root) (string, error) {
	for _, file := range []string{"kit/go.mod", "go.mod"} {
		raw, err := root.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		mod, err := modfile.Parse(file, raw, nil)
		if err != nil {
			return "", err
		}
		for _, req := range mod.Require {
			if req.Mod.Path == framework+"core" && semver.Major(req.Mod.Version) == "v1" {
				return req.Mod.Version, nil
			}
		}
	}
	return "v" + version, nil
}

func adapterModuleRelPath(name string) string {
	switch {
	case strings.HasPrefix(name, "obs/"):
		return "contrib/obs"
	case strings.HasPrefix(name, "nacos/"):
		return "contrib/nacos"
	default:
		return "contrib"
	}
}

func addAdapter(root *os.Root, name string, dry bool) error {
	raw, err := root.ReadFile("go.mod")
	if err != nil {
		return err
	}
	mod, err := modfile.Parse("go.mod", raw, nil)
	if err != nil {
		return err
	}
	path := adapterModuleRelPath(name)
	dep := framework + path
	if mod.Module == nil || mod.Module.Mod.Path == dep {
		return errors.New("missing module or self-dependency")
	}
	version, err := releaseVersion(root)
	if err != nil {
		return err
	}
	// SetRequire preserves annotations when promoting indirect dependencies
	// and requires one entry per module path.
	reqs := make([]*modfile.Require, 0, len(mod.Require)+1)
	seen := make(map[string]bool)
	for _, req := range mod.Require {
		if req.Mod.Path == dep {
			if semver.Compare(req.Mod.Version, version) > 0 {
				version = req.Mod.Version
			}
			continue
		}
		if seen[req.Mod.Path] {
			return fmt.Errorf("duplicate requirement %s", req.Mod.Path)
		}
		seen[req.Mod.Path] = true
		reqs = append(reqs, req)
	}
	mod.SetRequire(append(reqs, &modfile.Require{Mod: module.Version{Path: dep, Version: version}}))
	mod.Cleanup()
	data, err := mod.Format()
	if err != nil {
		return err
	}
	local, err := root.ReadFile(path + "/go.mod")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if local != nil && modfile.ModulePath(local) != dep {
		return fmt.Errorf("unexpected module at %s", path)
	}
	fmt.Printf("require %s %s\n", dep, version)
	if local != nil {
		fmt.Printf("go work use ./%s\n", path)
	}
	if dry {
		return nil
	}
	if err = replaceFile(root, "go.mod", data); err != nil {
		return err
	}
	if local != nil {
		if err = useAdapter(root, path, version, []string{path}); err != nil {
			return errors.Join(err, replaceFile(root, "go.mod", raw))
		}
	}
	return nil
}

func cmdAdapter(args []string) int {
	fs := newFlags("ggo gen adapter")
	dir := fs.String("root", ".", "project root")
	if len(args) < 2 || fs.Parse(args[2:]) != nil || fs.NArg() != 0 {
		return failMsg("ggo gen adapter", errors.New("usage: ggo gen adapter <port> <name> [--root=DIR]"))
	}
	port, name := args[0], args[1]
	categories := map[string]string{
		"config": "config", "registry": "registry", "tx": "data",
		"limiter": "resilience", "broker": "broker", "transport": "transport",
	}
	category := categories[port]
	if category == "" || !moduleNameRe.MatchString(name) || strings.HasSuffix(name, "_test") {
		return failMsg("ggo gen adapter", errors.New("invalid port or adapter name"))
	}
	root, err := os.OpenRoot(*dir)
	if err != nil {
		return failMsg("ggo gen adapter", err)
	}
	defer root.Close()
	path := "contrib/" + category + "/" + name
	if err = generateAdapter(root, path, port, name); err != nil {
		return failMsg("ggo gen adapter", err)
	}
	fmt.Printf("generated %s\n", path)
	return 0
}

func generateAdapter(root *os.Root, path, port, name string) (err error) {
	version, err := releaseVersion(root)
	if err != nil {
		return err
	}
	if err = root.MkdirAll(filepath.Dir(path), 0755); err != nil {
		return err
	}
	if err = root.Mkdir(path, 0755); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, root.RemoveAll(path))
		}
	}()
	modPrefix := framework
	if raw, rerr := root.ReadFile("go.mod"); rerr == nil {
		if m := modfile.ModulePath(raw); m != "" {
			modPrefix = strings.TrimSuffix(m, "/") + "/"
		}
	}
	data := struct{ Module, Port, Name, Version string }{modPrefix + path, port, name, version}
	files := map[string]string{
		"go.mod": "go.mod", "adapter.go": name + ".go",
		port + "_test.go": "spitest_test.go", "integration_test.go": "integration_test.go",
	}
	for src, dst := range files {
		raw, err := renderTemplate("templates/adapter/"+src+".tmpl", data)
		if err != nil {
			return err
		}
		if strings.HasSuffix(dst, ".go") {
			raw, err = format.Source(raw)
			if err != nil {
				return fmt.Errorf("format %s: %w", dst, err)
			}
		}
		if err = root.WriteFile(path+"/"+dst, raw, 0644); err != nil {
			return err
		}
	}
	return useAdapter(root, path, version, []string{"core", "kit", "testkit"})
}

// Keep all unpublished sibling pins in the developer workspace. Run go work
// use against a private copy so an error never leaves a half-written workspace.
func useAdapter(root *os.Root, path, version string, pins []string) error {
	raw, err := root.ReadFile("go.work")
	if errors.Is(err, os.ErrNotExist) {
		raw = []byte("go 1.26.0\n")
		if _, err = root.Stat("go.mod"); err == nil {
			raw = append(raw, "\nuse .\n"...)
		}
	} else if err != nil {
		return err
	}
	work, err := modfile.ParseWork("go.work", raw, nil)
	if err != nil {
		return err
	}
	for _, pin := range pins {
		local, err := root.ReadFile(pin + "/go.mod")
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if modfile.ModulePath(local) != framework+pin {
			continue
		}
		if err = work.AddReplace(framework+pin, version, "./"+pin, ""); err != nil {
			return err
		}
	}
	work.Cleanup()
	dir, err := filepath.Abs(root.Name())
	if err != nil {
		return err
	}
	tmp := ".ggo-" + rand.Text() + ".work"
	if err = root.WriteFile(tmp, modfile.Format(work.Syntax), 0644); err != nil {
		return err
	}
	defer func() { _ = root.Remove(tmp) }()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "go", "work", "use", "./"+path)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GOWORK="+filepath.Join(dir, tmp))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("go work use: %w\n%s", err, out)
	}
	return root.Rename(tmp, "go.work")
}

func replaceFile(root *os.Root, name string, data []byte) error {
	if fi, err := root.Lstat(name); err == nil && !fi.Mode().IsRegular() {
		return fmt.Errorf("%s must be a regular file", name)
	}
	tmp := ".ggo-" + rand.Text() + ".tmp"
	if dir := filepath.Dir(name); dir != "." {
		tmp = filepath.Join(dir, ".ggo-"+rand.Text()+".tmp")
	}
	defer func() { _ = root.Remove(tmp) }()
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL|syscall.O_NOFOLLOW, 0644)
	if err != nil {
		return err
	}
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Close()); err != nil {
		return err
	}
	return root.Rename(tmp, name)
}
