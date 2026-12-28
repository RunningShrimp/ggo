package mcp

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestUserGoCacheDirRejectsSymlinkAndForeignOwner(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "xdg"))
	t.Setenv("GOCACHE", "")
	base, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "ggo-mcp-gocache")
	for range 2 {
		got, err := userGoCacheDir()
		if err != nil || got != dir {
			t.Fatalf("cache %q, %v", got, err)
		}
	}
	info, err := os.Lstat(dir)
	if err != nil || info.Mode() != os.ModeDir|0700 {
		t.Fatalf("not a private directory: %v %v", info, err)
	}
	if privateCache(info, os.Getuid()+1) {
		t.Fatal("accepted another user's directory")
	}
	if err := os.Chmod(dir, os.ModeSetgid|0700); err != nil {
		t.Fatal(err)
	}
	if sgidInfo, err := os.Lstat(dir); err == nil && sgidInfo.Mode()&os.ModeSetgid != 0 && !privateCache(sgidInfo, os.Getuid()) {
		t.Fatal("rejected SGID private directory")
	}
	for _, perm := range []os.FileMode{0755, 0777, 0500} {
		if err := os.Chmod(dir, perm); err != nil {
			t.Fatal(err)
		}
		if got, err := userGoCacheDir(); err == nil || got != "" {
			t.Errorf("accepted mode %o", perm)
		}
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	if err := os.Symlink(target, dir); err != nil {
		t.Fatal(err)
	}
	if got, err := userGoCacheDir(); err == nil || got != "" {
		t.Fatalf("followed symlink: %s", got)
	}
	h := harness{opts: Options{Root: home, TestTimeout: 10}}
	if _, _, err := h.toolTest(t.Context(), nil, testIn{Target: "."}); err == nil || !strings.Contains(err.Error(), "GOCACHE") {
		t.Fatalf("should reject before launching process: %v", err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, []byte("not a directory"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := userGoCacheDir(); err == nil {
		t.Fatal("accepted a regular file")
	}
}

func TestUserGoCacheDirFallback(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	want := filepath.Join(tmp, "ggo-mcp-gocache-"+strconv.Itoa(os.Getuid()))
	got, err := userGoCacheDir()
	if err != nil || got != want {
		t.Fatalf("cache %q, %v", got, err)
	}
	info, err := os.Lstat(got)
	if err != nil || info.Mode() != os.ModeDir|0700 {
		t.Fatalf("not a private directory: %v %v", info, err)
	}
}
