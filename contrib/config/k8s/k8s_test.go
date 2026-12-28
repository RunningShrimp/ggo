package k8sconfig_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	cfg "github.com/RunningShrimp/ggo/contrib/config/k8s"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func source(t *testing.T, dir, file string, opts ...cfg.Option) *cfg.Source {
	t.Helper()
	s, err := cfg.New(append([]cfg.Option{cfg.WithMountDir(dir), cfg.WithFile(file), cfg.WithDebounce(25 * time.Millisecond)}, opts...)...)
	check(t, err)
	return s
}

func TestConfigSource(t *testing.T) {
	factory := func(t *testing.T) *cfg.Source {
		dir := t.TempDir()
		check(t, os.WriteFile(filepath.Join(dir, "config.json"), []byte("{}"), 0600))
		return source(t, dir, "config.json")
	}
	spitest.TestConfigSource(t, func(t *testing.T) spi.ConfigSource { return factory(t) })
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component { return factory(t) })
}

func rotate(t *testing.T, dir, name, data string) {
	t.Helper()
	dst := filepath.Join(dir, name)
	check(t, os.Mkdir(dst, 0700))
	check(t, os.WriteFile(filepath.Join(dst, "config.yaml"), []byte(data), 0600))
	tmp := filepath.Join(dir, "..data_tmp")
	check(t, os.Symlink(name, tmp))
	check(t, os.Rename(tmp, filepath.Join(dir, "..data")))
}

func expect(t *testing.T, ch <-chan spi.ConfigEvent, format spi.ConfigFormat, want string) {
	t.Helper()
	select {
	case ev, ok := <-ch:
		digest := sha256.Sum256([]byte(want))
		if !ok || ev.Format != format || string(ev.Data) != want || ev.Version != hex.EncodeToString(digest[:]) {
			t.Fatalf("event %+v, want %q", ev, want)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing update")
	}
}

func TestK8sSourceAtomicSymlinkRotation(t *testing.T) {
	dir := t.TempDir()
	rotate(t, dir, "..2026_12_12_00_00_00", "key: old")
	check(t, os.Symlink("..data/config.yaml", filepath.Join(dir, "config.yaml")))
	s := source(t, dir, "config.yaml", cfg.WithName("mounted"))
	ev, err := s.Load(t.Context())
	check(t, err)
	if s.Name() != "mounted" || string(ev.Data) != "key: old" || ev.Format != spi.FormatYAML {
		t.Fatalf("initial snapshot: %v %s", ev, s.Name())
	}
	ch, err := s.Watch(t.Context())
	check(t, err)
	rotate(t, dir, "..2026_12_12_00_00_01", "key: partial")
	rotate(t, dir, "..2026_12_12_00_00_02", "key: new")
	expect(t, ch, spi.FormatYAML, "key: new")
	rotate(t, dir, "..2026_12_12_00_00_03", "key: new")
	select {
	case e := <-ch:
		t.Fatalf("duplicate update: %+v", e)
	case <-time.After(150 * time.Millisecond):
	}
	rotate(t, dir, "..2026_12_12_00_00_04", "key: final")
	expect(t, ch, spi.FormatYAML, "key: final")
	check(t, s.OnStop(t.Context()))
	if _, ok := <-ch; ok {
		t.Fatal("event after shutdown")
	}
	if err := s.Health(t.Context()); err == nil {
		t.Fatal("stopped source healthy")
	}
}

func TestK8sSourceRejectsSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	check(t, os.WriteFile(filepath.Join(base, "config.json"), []byte("{}"), 0600))
	for _, tc := range []struct{ link, dst string }{
		{"..data", ".."}, {"..data", base}, {"..data", "."},
		{"config.json", "../config.json"}, {"config.json", filepath.Join(base, "config.json")},
		{"..version/config.json", "../config.json"},
	} {
		t.Run(tc.link+"->"+tc.dst, func(t *testing.T) {
			dir, err := os.MkdirTemp(base, "mount")
			check(t, err)
			if tc.link == "..data" || tc.link == "..version/config.json" {
				check(t, os.WriteFile(filepath.Join(dir, "config.json"), []byte("{}"), 0600))
			}
			if tc.link == "..version/config.json" {
				check(t, os.Mkdir(filepath.Join(dir, "..version"), 0700))
				check(t, os.Symlink("..version", filepath.Join(dir, "..data")))
			}
			check(t, os.Symlink(tc.dst, filepath.Join(dir, tc.link)))
			s := source(t, dir, "config.json")
			if ev, err := s.Load(t.Context()); err == nil || len(ev.Data) != 0 {
				t.Fatalf("unconfined read %v %v", ev, err)
			}
		})
	}
}

func TestK8sSourcePlainDirectory(t *testing.T) {
	dir := t.TempDir()
	write := func(data string) {
		check(t, os.WriteFile(filepath.Join(dir, "app"), []byte(data), 0600))
	}
	write("{}")
	errs := make(chan error, 4)
	s := source(t, dir, "app", cfg.WithFormat(spi.FormatJSON), cfg.WithMaxBytes(3), cfg.WithOnError(func(err error) { errs <- err }))
	check(t, s.OnStart(t.Context()))
	ch, err := s.Watch(t.Context())
	check(t, err)
	if _, err := s.Watch(t.Context()); err == nil {
		t.Fatal("second watch accepted")
	}
	write("[11]")
	select {
	case err := <-errs:
		if err == nil {
			t.Fatal("no error for oversized data")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing error callback")
	}
	write("[1]")
	expect(t, ch, spi.FormatJSON, "[1]")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Load(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled load %v", err)
	}
	check(t, s.OnStop(t.Context()))
}

func TestK8sSourceInvalidOptions(t *testing.T) {
	for _, opt := range []cfg.Option{nil, cfg.WithName(""), cfg.WithMountDir(""), cfg.WithFile(""), cfg.WithFile(".."), cfg.WithFile("../secret.json"), cfg.WithFile("/root/secret.json"), cfg.WithFile("data.xyz"), cfg.WithFormat(55), cfg.WithDebounce(-1), cfg.WithMaxBytes(0), cfg.WithOnError(nil)} {
		if _, err := cfg.New(cfg.WithMountDir(t.TempDir()), cfg.WithFile("config.yml"), opt); err == nil {
			t.Fatal("invalid option accepted")
		}
	}
	if _, err := cfg.New(); err == nil {
		t.Fatal("empty source")
	}
}

func TestK8sSourceNestedFileWatchAndRejectsNonDirGeneration(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	check(t, os.Mkdir(sub, 0700))
	check(t, os.WriteFile(filepath.Join(sub, "config.json"), []byte(`{"v":1}`), 0600))
	s := source(t, dir, filepath.Join("sub", "config.json"))
	if _, err := s.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	ch, err := s.Watch(t.Context())
	check(t, err)
	check(t, os.WriteFile(filepath.Join(sub, "config.json"), []byte(`{"v":2}`), 0600))
	expect(t, ch, spi.FormatJSON, `{"v":2}`)
	check(t, s.OnStop(t.Context()))

	// Reject ..data pointing to a symlink instead of a real directory.
	mount := t.TempDir()
	realDir := filepath.Join(mount, "real")
	check(t, os.Mkdir(realDir, 0700))
	check(t, os.WriteFile(filepath.Join(realDir, "config.json"), []byte("{}"), 0600))
	check(t, os.Symlink("real", filepath.Join(mount, "alias")))
	check(t, os.Symlink("alias", filepath.Join(mount, "..data")))
	s2 := source(t, mount, "config.json")
	if _, err := s2.Load(t.Context()); err == nil {
		t.Fatal("expected symlink generation rejected as non-directory")
	}
}
