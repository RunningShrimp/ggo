package analyzer

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func putWorkspace(t *testing.T, dir, name, body string) {
	t.Helper()
	file := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(file), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), 0644); err != nil {
		t.Fatal(err)
	}
}

func TestWorkspace_DiscoverGoWork(t *testing.T) {
	root := t.TempDir()
	putWorkspace(t, root, "go.work", "go 1.26.0\nuse .\nuse (\n \"./service one\" // quoted path\n ./service-two\n)\n")
	want := []WorkspaceModule{
		{Dir: root, Path: "example.org/root"},
		{Dir: filepath.Join(root, "service one"), Path: "example.org/first"},
		{Dir: filepath.Join(root, "service-two"), Path: "example.org/second"},
	}
	for _, m := range want {
		putWorkspace(t, m.Dir, "go.mod", "module "+m.Path+" // module name\ngo 1.26.0\n")
	}
	putWorkspace(t, want[1].Dir, "nested/package.go", "package nested\n")
	file, got, err := DiscoverWorkspace(filepath.Join(root, "service one", "nested"))
	if err != nil || file != filepath.Join(root, "go.work") || !slices.Equal(got, want) {
		t.Fatalf("DiscoverWorkspace()=(%q,%+v,%v)", file, got, err)
	}
}

func TestWorkspaceRejectsInvalidOrEscapingModules(t *testing.T) {
	root := t.TempDir()
	work := filepath.Join(root, "work")
	putWorkspace(t, root, "external/go.mod", "module example.org/external\n")
	putWorkspace(t, work, "bad/go.mod", "go 1.26.0\n")
	if err := os.Symlink("../external", filepath.Join(work, "outside")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := DiscoverWorkspace(work); err == nil {
		t.Fatal("missing go.work accepted")
	}
	for _, body := range []string{"use (", "use ../external", "use ./outside", "use ./bad", "use ./missing", "go 1.26.0"} {
		putWorkspace(t, work, "go.work", body+"\n")
		if _, _, err := DiscoverWorkspace(work); err == nil {
			t.Errorf("accepted %q", body)
		}
	}
}

func TestWorkspaceRunReportsChangedAndDirectDependents(t *testing.T) {
	t.Setenv("GOWORK", "off")
	root := t.TempDir()
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	putWorkspace(t, root, "go.work", "go 1.26.0\nuse (\n .\n ./lib\n ./direct\n ./transitive\n)\nreplace example.org/lib v0.0.0 => ./lib\nreplace example.org/direct v0.0.0 => ./direct\n")
	for _, name := range []string{".", "lib", "direct", "transitive"} {
		id := name
		if name == "." {
			id = "root"
		}
		mod := "module example.org/" + id + "\ngo 1.26.0\n"
		src := "package " + id + "\n"
		if name == "direct" {
			mod += "require example.org/lib v0.0.0\n"
			src += "import _ \"example.org/lib\"\n"
		}
		if name == "transitive" {
			mod += "require (\n example.org/direct v0.0.0\n example.org/lib v0.0.0 // indirect\n)\n"
			src += "import _ \"example.org/direct\"\n"
		}
		putWorkspace(t, root, filepath.Join(name, "go.mod"), mod)
		putWorkspace(t, root, filepath.Join(name, "main.go"), src+"func init() {}\n")
	}
	putWorkspace(t, root, "lib/api.go", "package lib\nconst Key=1\n")
	git("init")
	git("add", ".")
	git("-c", "user.email=local@example.org", "-c", "user.name=Test", "-c", "commit.gpgsign=false", "commit", "-m", "fixture")
	opt := Options{Root: filepath.Join(root, "direct"), Workspace: true, Mode: ModeDiff}
	rep, err := Run(opt)
	if err != nil || !rep.Passed || rep.Total != 0 {
		t.Fatalf("unchanged: %+v, %v", rep, err)
	}
	putWorkspace(t, root, "lib/api.go", "package lib\nconst Key=2\n")
	putWorkspace(t, root, "direct/consumer.go", "package direct\nfunc init() {}\n")
	checkDiff := func(want ...string) {
		t.Helper()
		rep, err := Run(opt)
		if err != nil || rep.Passed || rep.Total != len(want) || rep.Mode != ModeDiff {
			t.Fatalf("diff: %+v, %v", rep, err)
		}
		var got []string
		for _, v := range rep.Violations {
			if v.Rule != "GGO003" {
				t.Fatalf("unexpected diagnostic %+v", v)
			}
			got = append(got, v.Module+"/"+v.Path)
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	checkDiff("example.org/direct/consumer.go", "example.org/direct/main.go", "example.org/lib/main.go", "example.org/transitive/main.go")
	if err := os.Remove(filepath.Join(root, "direct", "consumer.go")); err != nil {
		t.Fatal(err)
	}
	checkDiff("example.org/direct/main.go", "example.org/lib/main.go", "example.org/transitive/main.go")
	if err := os.Remove(filepath.Join(root, "lib", "api.go")); err != nil {
		t.Fatal(err)
	}
	checkDiff("example.org/direct/main.go", "example.org/lib/main.go", "example.org/transitive/main.go")
	opt.Mode = ModeAudit
	opt.MaxItems = 2
	rep, err = Run(opt)
	if err != nil || rep.Passed || rep.Total != 4 || !rep.Truncated || len(rep.Violations) != 2 {
		t.Fatalf("audit cap: %+v, %v", rep, err)
	}
	data, err := json.Marshal(rep)
	if err != nil || !strings.Contains(string(data), `"module":"example.org/`) {
		t.Fatalf("report: %s %v", data, err)
	}
	data, err = json.Marshal(Violation{})
	if err != nil || strings.Contains(string(data), `"module"`) {
		t.Fatalf("empty Module should be omitted: %s", data)
	}
}

func TestWorkspaceAcceptsAbsolutePathWithinRoot(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "service")
	putWorkspace(t, root, "go.work", "go 1.26.0\nuse "+dir+"\n")
	putWorkspace(t, dir, "go.mod", "module example.org/service\n")
	_, modules, err := DiscoverWorkspace(root)
	if err != nil || len(modules) != 1 || modules[0].Dir != dir {
		t.Fatalf("internal absolute path: %+v, %v", modules, err)
	}
}
