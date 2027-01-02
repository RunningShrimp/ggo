package yaml

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

func checkK8s(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func newTestK8sSource(t *testing.T, dir, file string, opts ...K8sOption) *K8sSource {
	t.Helper()
	base := []K8sOption{WithK8sMountDir(dir), WithK8sFile(file), WithK8sDebounce(25 * time.Millisecond)}
	s, err := NewK8sSource(append(base, opts...)...)
	checkK8s(t, err)
	return s
}

func TestK8sConfigSourceSPI(t *testing.T) {
	factory := func(t *testing.T) *K8sSource {
		dir := t.TempDir()
		checkK8s(t, os.WriteFile(filepath.Join(dir, "config.json"), []byte("{}"), 0o600))
		return newTestK8sSource(t, dir, "config.json")
	}
	spitest.TestConfigSource(t, func(t *testing.T) spi.ConfigSource { return factory(t) })
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component { return factory(t) })
}

func rotateK8s(t *testing.T, dir, name, data string) {
	t.Helper()
	dst := filepath.Join(dir, name)
	checkK8s(t, os.Mkdir(dst, 0o700))
	checkK8s(t, os.WriteFile(filepath.Join(dst, "config.yaml"), []byte(data), 0o600))
	tmp := filepath.Join(dir, "..data_tmp")
	checkK8s(t, os.Symlink(name, tmp))
	checkK8s(t, os.Rename(tmp, filepath.Join(dir, "..data")))
}

func expectK8sEvent(t *testing.T, ch <-chan spi.ConfigEvent, format spi.ConfigFormat, want string) {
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
	rotateK8s(t, dir, "..2026_12_12_00_00_00", "key: old")
	checkK8s(t, os.Symlink("..data/config.yaml", filepath.Join(dir, "config.yaml")))
	s := newTestK8sSource(t, dir, "config.yaml", WithK8sName("mounted"))
	ev, err := s.Load(t.Context())
	checkK8s(t, err)
	if s.Name() != "mounted" || string(ev.Data) != `{"key":"old"}` || ev.Format != spi.FormatJSON {
		t.Fatalf("initial snapshot: %v %s", ev, s.Name())
	}
	ch, err := s.Watch(t.Context())
	checkK8s(t, err)
	rotateK8s(t, dir, "..2026_12_12_00_00_01", "key: partial")
	rotateK8s(t, dir, "..2026_12_12_00_00_02", "key: new")
	expectK8sEvent(t, ch, spi.FormatJSON, `{"key":"new"}`)
	rotateK8s(t, dir, "..2026_12_12_00_00_03", "key: new")
	select {
	case e := <-ch:
		t.Fatalf("duplicate update: %+v", e)
	case <-time.After(150 * time.Millisecond):
	}
	rotateK8s(t, dir, "..2026_12_12_00_00_04", "key: final")
	expectK8sEvent(t, ch, spi.FormatJSON, `{"key":"final"}`)
	checkK8s(t, s.OnStop(t.Context()))
	if _, ok := <-ch; ok {
		t.Fatal("event after shutdown")
	}
	if err := s.Health(t.Context()); err == nil {
		t.Fatal("stopped source healthy")
	}
}

func TestK8sSourceRejectsSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	checkK8s(t, os.WriteFile(filepath.Join(base, "config.json"), []byte("{}"), 0o600))
	for _, tc := range []struct{ link, dst string }{
		{"..data", ".."}, {"..data", base}, {"..data", "."},
		{"config.json", "../config.json"}, {"config.json", filepath.Join(base, "config.json")},
		{"..version/config.json", "../config.json"},
	} {
		t.Run(tc.link+"->"+tc.dst, func(t *testing.T) {
			dir, err := os.MkdirTemp(base, "mount")
			checkK8s(t, err)
			if tc.link == "..data" || tc.link == "..version/config.json" {
				checkK8s(t, os.WriteFile(filepath.Join(dir, "config.json"), []byte("{}"), 0o600))
			}
			if tc.link == "..version/config.json" {
				checkK8s(t, os.Mkdir(filepath.Join(dir, "..version"), 0o700))
				checkK8s(t, os.Symlink("..version", filepath.Join(dir, "..data")))
			}
			checkK8s(t, os.Symlink(tc.dst, filepath.Join(dir, tc.link)))
			s := newTestK8sSource(t, dir, "config.json")
			if ev, err := s.Load(t.Context()); err == nil || len(ev.Data) != 0 {
				t.Fatalf("unconfined read %v %v", ev, err)
			}
		})
	}
}

func TestK8sSourcePlainDirectoryAndEmptyFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name, data string) {
		checkK8s(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600))
	}
	write("app", "")
	errs := make(chan error, 4)
	s := newTestK8sSource(t, dir, "app",
		WithK8sFormat(spi.FormatJSON),
		WithK8sMaxBytes(3),
		WithK8sOnError(func(err error) { errs <- err }),
	)
	checkK8s(t, s.OnStart(t.Context()))
	ev, err := s.Load(t.Context())
	checkK8s(t, err)
	if string(ev.Data) != "{}" {
		t.Fatalf("expected empty JSON file to yield {}, got %q", ev.Data)
	}

	write("empty.yaml", "   \n")
	ys := newTestK8sSource(t, dir, "empty.yaml")
	yev, err := ys.Load(t.Context())
	checkK8s(t, err)
	if yev.Format != spi.FormatJSON || string(yev.Data) != "{}" {
		t.Fatalf("expected empty YAML file to yield FormatJSON {}, got %+v", yev)
	}
	write("bad.json", "{")
	bs := newTestK8sSource(t, dir, "bad.json")
	if _, err := bs.Load(t.Context()); err == nil {
		t.Fatal("expected malformed JSON snapshot rejected")
	}
	write("ws.json", "  \n\t ")
	ws := newTestK8sSource(t, dir, "ws.json")
	wev, err := ws.Load(t.Context())
	checkK8s(t, err)
	if wev.Format != spi.FormatJSON || string(wev.Data) != "{}" {
		t.Fatalf("expected whitespace-only JSON file to yield {}, got %+v", wev)
	}

	ch, err := s.Watch(t.Context())
	checkK8s(t, err)
	if _, err := s.Watch(t.Context()); err == nil {
		t.Fatal("second watch accepted")
	}
	write("app", "[11]")
	select {
	case err := <-errs:
		if err == nil {
			t.Fatal("no error for oversized data")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("missing error callback")
	}
	write("app", "[1]")
	expectK8sEvent(t, ch, spi.FormatJSON, "[1]")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Load(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled load %v", err)
	}
	checkK8s(t, s.OnStop(t.Context()))
}

func TestK8sSourceWatchRestartableAndNilContext(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "config.json")
	checkK8s(t, os.WriteFile(path, []byte(`{"v":1}`), 0o600))
	s := newTestK8sSource(t, dir, "config.json")

	var nilCtx context.Context
	if _, err := s.Load(nilCtx); err == nil {
		t.Fatal("expected error for nil Load context")
	}
	if _, err := s.Watch(nilCtx); err == nil {
		t.Fatal("expected error for nil Watch context")
	}
	if err := s.OnStop(nilCtx); err == nil {
		t.Fatal("expected error for nil OnStop context")
	}

	_, err := s.Load(t.Context())
	checkK8s(t, err)
	ctx1, cancel1 := context.WithCancel(t.Context())
	ch1, err := s.Watch(ctx1)
	checkK8s(t, err)
	cancel1()
	select {
	case _, ok := <-ch1:
		if ok {
			t.Fatal("expected ch1 closed after cancel")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("ch1 did not close after cancel")
	}

	// Watch must be restartable after ctx cancellation.
	ch2, err := s.Watch(t.Context())
	checkK8s(t, err)
	checkK8s(t, os.WriteFile(path, []byte(`{"v":2}`), 0o600))
	expectK8sEvent(t, ch2, spi.FormatJSON, `{"v":2}`)
	checkK8s(t, s.OnStop(t.Context()))
}

func TestK8sSourceInvalidOptions(t *testing.T) {
	invalid := []K8sOption{
		nil,
		WithK8sName(""),
		WithK8sMountDir(""),
		WithK8sFile(""),
		WithK8sFile(".."),
		WithK8sFile("../secret.json"),
		WithK8sFile("/root/secret.json"),
		WithK8sFormat(spi.FormatUnknown),
		WithK8sFormat(55),
		WithK8sDebounce(-1),
		WithK8sMaxBytes(0),
		WithK8sOnError(nil),
	}
	for _, opt := range invalid {
		if _, err := NewK8sSource(WithK8sMountDir(t.TempDir()), WithK8sFile("config.yml"), opt); err == nil {
			t.Fatal("invalid option accepted")
		}
	}
	if _, err := NewK8sSource(WithK8sMountDir(t.TempDir()), WithK8sFile("data.xyz")); err == nil {
		t.Fatal("unknown extension accepted without explicit format")
	}
	if _, err := NewK8sSource(); err == nil {
		t.Fatal("empty source accepted")
	}
}

func TestK8sSourceNestedFileWatchAndRejectsNonDirGeneration(t *testing.T) {
	dir := t.TempDir()
	sub := filepath.Join(dir, "sub")
	checkK8s(t, os.Mkdir(sub, 0o700))
	checkK8s(t, os.WriteFile(filepath.Join(sub, "config.json"), []byte(`{"v":1}`), 0o600))
	s := newTestK8sSource(t, dir, filepath.Join("sub", "config.json"))
	if _, err := s.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	ch, err := s.Watch(t.Context())
	checkK8s(t, err)
	checkK8s(t, os.WriteFile(filepath.Join(sub, "config.json"), []byte(`{"v":2}`), 0o600))
	expectK8sEvent(t, ch, spi.FormatJSON, `{"v":2}`)
	checkK8s(t, s.OnStop(t.Context()))

	// Reject ..data pointing to a symlink instead of a real directory.
	mount := t.TempDir()
	realDir := filepath.Join(mount, "real")
	checkK8s(t, os.Mkdir(realDir, 0o700))
	checkK8s(t, os.WriteFile(filepath.Join(realDir, "config.json"), []byte("{}"), 0o600))
	checkK8s(t, os.Symlink("real", filepath.Join(mount, "alias")))
	checkK8s(t, os.Symlink("alias", filepath.Join(mount, "..data")))
	s2 := newTestK8sSource(t, mount, "config.json")
	if _, err := s2.Load(t.Context()); err == nil {
		t.Fatal("expected symlink generation rejected as non-directory")
	}
}

func TestK8sDelayedReadRestartsDebounce(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"old", "next"} {
		path := filepath.Join(dir, name)
		checkK8s(t, os.Mkdir(path, 0o700))
		checkK8s(t, os.WriteFile(filepath.Join(path, "config.yaml"), []byte(name), 0o600))
	}
	link, tmp := filepath.Join(dir, "..data"), filepath.Join(dir, "..data_tmp")
	checkK8s(t, os.Symlink("old", link))
	checkK8s(t, os.Symlink("next", tmp))
	const window = 50 * time.Millisecond
	s, err := NewK8sSource(WithK8sMountDir(dir), WithK8sFile("config.yaml"), WithK8sDebounce(window))
	checkK8s(t, err)
	_, err = s.Load(t.Context())
	checkK8s(t, err)
	out, err := s.Watch(t.Context())
	checkK8s(t, err)
	defer func() { _ = s.OnStop(t.Context()) }()
	s.mu.Lock()
	time.Sleep(2 * window)
	start := time.Now()
	err = os.Rename(tmp, link)
	s.mu.Unlock()
	checkK8s(t, err)
	select {
	case ev := <-out:
		if elapsed := time.Since(start); elapsed < window || ev.Format != spi.FormatJSON || string(ev.Data) != `"next"` {
			t.Fatalf("published %+v after %v, want \"next\" FormatJSON after at least %v", ev, elapsed, window)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("replacement was never published")
	}
}
