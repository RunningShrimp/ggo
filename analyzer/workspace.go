package analyzer

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/mod/modfile"
)

type WorkspaceModule struct {
	Dir  string // absolute directory
	Path string // go.mod module path
}

// DiscoverWorkspace resolves use directives within the nearest go.work directory.
func DiscoverWorkspace(startDir string) (workFile string, modules []WorkspaceModule, err error) {
	return workspace(Options{Root: startDir, Workspace: true})
}

func workspace(opt Options) (string, []WorkspaceModule, error) {
	dir, err := filepath.Abs(opt.Root)
	if err != nil {
		return "", nil, err
	}
	if !opt.Workspace {
		return "", []WorkspaceModule{{Dir: dir}}, nil
	}
	dir = findUp(dir, "go.work")
	file := filepath.Join(dir, "go.work")
	root, err := os.OpenRoot(dir)
	if err != nil {
		return "", nil, err
	}
	defer root.Close()
	raw, err := root.ReadFile("go.work")
	if err != nil {
		return "", nil, err
	}
	w, err := modfile.ParseWork(file, raw, nil)
	if err != nil {
		return "", nil, err
	}
	if len(w.Use) == 0 {
		return "", nil, fmt.Errorf("%s: no modules", file)
	}
	var modules []WorkspaceModule
	owners := map[string]string{}
	deps := map[string][]string{}
	for _, u := range w.Use {
		subdir := filepath.Clean(relTo(dir, u.Path))
		name := filepath.Join(subdir, "go.mod")
		data, err := root.ReadFile(name)
		if err != nil {
			return "", nil, err
		}
		m, err := modfile.ParseLax(name, data, nil)
		if err != nil {
			return "", nil, err
		}
		if m.Module == nil {
			return "", nil, fmt.Errorf("%s: missing module", name)
		}
		path := m.Module.Mod.Path
		modules = append(modules, WorkspaceModule{Dir: filepath.Join(dir, subdir), Path: path})
		owners[subdir] = path
		for _, req := range m.Require {
			if !req.Indirect {
				deps[path] = append(deps[path], req.Mod.Path)
			}
		}
	}
	if opt.Mode == ModeDiff {
		changed, err := ChangedFiles(dir, opt.DiffBase)
		if err != nil {
			return "", nil, err
		}
		touched := map[string]bool{}
		for path := range changed {
			for d := filepath.Dir(path); ; d = filepath.Dir(d) {
				if owner := owners[d]; owner != "" || d == "." {
					touched[owner] = true
					break
				}
			}
		}
		modules = slices.DeleteFunc(modules, func(m WorkspaceModule) bool {
			return !changed["go.work"] && !touched[m.Path] && !slices.ContainsFunc(deps[m.Path], func(path string) bool { return touched[path] })
		})
	}
	return file, modules, nil
}
