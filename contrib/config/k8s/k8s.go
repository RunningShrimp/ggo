// Package k8sconfig reads ConfigMaps and Secrets mounted by kubelet. It watches
// the mount directory, pins one generation per read, and never calls the API.
package k8sconfig

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/fsnotify/fsnotify"
)

type config struct {
	name, dir, file string
	format          spi.ConfigFormat
	max             int64
	debounce        time.Duration
	onError         func(error)
}

type Option func(*config) error

func WithName(name string) Option          { return func(c *config) error { c.name = name; return nil } }
func WithMountDir(dir string) Option       { return func(c *config) error { c.dir = dir; return nil } }
func WithFile(relPath string) Option       { return func(c *config) error { c.file = relPath; return nil } }
func WithFormat(f spi.ConfigFormat) Option { return func(c *config) error { c.format = f; return nil } }
func WithMaxBytes(n int64) Option          { return func(c *config) error { c.max = n; return nil } }
func WithDebounce(d time.Duration) Option {
	return func(c *config) error { c.debounce = d; return nil }
}
func WithOnError(fn func(error)) Option { return func(c *config) error { c.onError = fn; return nil } }

type Source struct {
	cfg     config
	mu      sync.Mutex
	last    string
	cancel  context.CancelFunc
	done    chan struct{}
	stopped bool
}

func New(opts ...Option) (*Source, error) {
	c := config{name: "k8s", max: 4 << 20, debounce: 150 * time.Millisecond, onError: func(err error) { slog.Error("k8sconfig: reload failed", "error", err) }}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("k8sconfig: nil option")
		}
		if err := opt(&c); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(c.name) == "" || strings.TrimSpace(c.dir) == "" || !filepath.IsLocal(c.file) || filepath.Clean(c.file) != c.file || c.file == "." || c.max <= 0 || c.debounce < 0 || c.onError == nil {
		return nil, errors.New("k8sconfig: invalid source configuration")
	}
	if c.format == spi.FormatUnknown {
		switch strings.ToLower(filepath.Ext(c.file)) {
		case ".json":
			c.format = spi.FormatJSON
		case ".yaml", ".yml":
			c.format = spi.FormatYAML
		}
	}
	if c.format != spi.FormatJSON && c.format != spi.FormatYAML {
		return nil, errors.New("k8sconfig: unsupported format")
	}
	dir, err := filepath.Abs(c.dir)
	if err != nil {
		return nil, err
	}
	c.dir = dir
	return &Source{cfg: c}, nil
}

func (s *Source) Name() string                      { return s.cfg.name }
func (s *Source) OnStart(ctx context.Context) error { return s.Health(ctx) }
func (s *Source) Health(ctx context.Context) error  { _, err := s.Load(ctx); return err }
func (s *Source) OnStop(ctx context.Context) error {
	s.mu.Lock()
	s.stopped = true
	done := s.done
	if s.cancel != nil {
		s.cancel()
	}
	s.mu.Unlock()
	if done == nil {
		return nil
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Scope even the final file lookup to the selected generation. An inner link
// cannot refer to a sibling generation or to a different file on the mount.
func (c config) snapshot() ([]byte, error) {
	root, err := os.OpenRoot(c.dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat("..data")
	switch {
	case errors.Is(err, os.ErrNotExist):
		return c.read(root)
	case err != nil:
		return nil, err
	case info.Mode()&os.ModeSymlink == 0:
		return nil, errors.New("k8sconfig: ..data must be a symlink")
	}
	name, err := root.Readlink("..data")
	if err != nil {
		return nil, err
	}
	if !filepath.IsLocal(name) || name == "." || filepath.Base(name) != name {
		return nil, errors.New("k8sconfig: generation must be a direct subdirectory")
	}
	dirInfo, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !dirInfo.IsDir() {
		return nil, errors.New("k8sconfig: generation must be a real directory")
	}
	mount, err := filepath.EvalSymlinks(c.dir)
	if err != nil {
		return nil, err
	}
	target, err := filepath.EvalSymlinks(filepath.Join(mount, name))
	if err != nil {
		return nil, err
	}
	if filepath.Dir(target) != mount || filepath.Base(target) != name {
		return nil, errors.New("k8sconfig: invalid generation link")
	}
	gen, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	defer gen.Close()
	return c.read(gen)
}

func (c config) read(root *os.Root) ([]byte, error) {
	info, err := root.Stat(c.file)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > c.max {
		return nil, errors.New("k8sconfig: expected regular file within byte limit")
	}
	f, err := root.Open(c.file)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, info.Size()+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) != info.Size() || len(data) == 0 {
		return nil, errors.New("k8sconfig: empty file or size changed during read")
	}
	return data, nil
}

func (s *Source) Load(ctx context.Context) (spi.ConfigEvent, error) {
	var ev spi.ConfigEvent
	if err := ctx.Err(); err != nil {
		return ev, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return ev, errors.New("k8sconfig: stopped")
	}
	data, err := s.cfg.snapshot()
	if err != nil {
		return ev, fmt.Errorf("k8sconfig: read snapshot: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return ev, err
	}
	sum := sha256.Sum256(data)
	s.last = hex.EncodeToString(sum[:])
	return spi.ConfigEvent{Data: data, Format: s.cfg.format, Version: s.last}, nil
}

func (s *Source) Watch(ctx context.Context) (<-chan spi.ConfigEvent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || s.cancel != nil {
		return nil, errors.New("k8sconfig: stopped or already watching")
	}
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	if err := w.Add(s.cfg.dir); err != nil {
		return nil, errors.Join(err, w.Close())
	}
	if relDir := filepath.Dir(s.cfg.file); relDir != "." {
		if err := w.Add(filepath.Join(s.cfg.dir, relDir)); err != nil {
			return nil, errors.Join(err, w.Close())
		}
	}
	out := make(chan spi.ConfigEvent, 1)
	watchCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.done = make(chan struct{})
	go s.watch(watchCtx, w, out, s.last)
	return out, nil
}

func (s *Source) watch(ctx context.Context, w *fsnotify.Watcher, out chan spi.ConfigEvent, last string) {
	defer close(s.done)
	defer close(out)
	defer w.Close()
	defer s.cancel()
	defer func() {
		if rec := recover(); rec != nil {
			slog.Error("k8sconfig: watch panic", "panic", rec)
		}
	}()
	data := filepath.Join(s.cfg.dir, "..data")
	file := filepath.Join(s.cfg.dir, s.cfg.file)
	link, _ := os.Lstat(data)
	timer := time.NewTimer(s.cfg.debounce) // Cover changes between Load and watch registration.
	defer timer.Stop()
	rotated := func() bool {
		now, err := os.Lstat(data)
		if err != nil || os.SameFile(now, link) {
			return false
		}
		link = now
		timer.Reset(s.cfg.debounce)
		return true
	}
	var tick <-chan time.Time
	if runtime.GOOS == "darwin" {
		// kqueue may coalesce an atomic replacement into ..data_tmp creation.
		// Confirm the inode change of ..data itself before scheduling a reload.
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		tick = ticker.C
	}
	for {
		select {
		case <-ctx.Done():
			return
		case err, ok := <-w.Errors:
			if !ok {
				return
			}
			s.report(err)
		case e, ok := <-w.Events:
			if !ok {
				return
			}
			if !e.Has(fsnotify.Create | fsnotify.Rename | fsnotify.Write) {
				continue
			}
			if e.Name == data {
				link, _ = os.Lstat(data)
				timer.Reset(s.cfg.debounce)
			} else if e.Name == file {
				if _, err := os.Lstat(data); errors.Is(err, os.ErrNotExist) {
					timer.Reset(s.cfg.debounce)
				}
			}
		case <-tick:
			rotated()
		case <-timer.C:
			ev, err := s.Load(ctx)
			if ctx.Err() != nil {
				return
			}
			// A queued notification or a blocked read may outlive the
			// generation for which this timer was armed.
			if rotated() {
				continue
			}
			if err != nil {
				s.report(err)
				continue
			}
			if ev.Version == last {
				continue
			}
			last = ev.Version
			select {
			case <-out:
			default:
			}
			out <- ev
		}
	}
}

func (s *Source) report(err error) {
	defer func() {
		if recover() != nil {
			slog.Error("k8sconfig: error callback panicked")
		}
	}()
	s.cfg.onError(err)
}
