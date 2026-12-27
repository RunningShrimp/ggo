package k8sconfig

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Delay the startup read until a new generation is already visible. An
// outstanding timer for the old link cannot cover the new link's quiet time.
func TestK8sDelayedReadRestartsDebounce(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"old", "next"} {
		path := filepath.Join(dir, name)
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(path, "config.yaml"), []byte(name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	link, tmp := filepath.Join(dir, "..data"), filepath.Join(dir, "..data_tmp")
	if err := os.Symlink("old", link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("next", tmp); err != nil {
		t.Fatal(err)
	}
	const window = 50 * time.Millisecond
	s, err := New(WithMountDir(dir), WithFile("config.yaml"), WithDebounce(window))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	out, err := s.Watch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer s.OnStop(t.Context())
	s.mu.Lock()
	time.Sleep(2 * window)
	start := time.Now()
	err = os.Rename(tmp, link)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-out:
		if elapsed := time.Since(start); elapsed < window || string(ev.Data) != "next" {
			t.Fatalf("published %q after %v, want next after at least %v", ev.Data, elapsed, window)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("replacement was never published")
	}
}
