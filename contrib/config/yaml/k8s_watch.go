package yaml

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/fsnotify/fsnotify"
)

const (
	defaultK8sName     = "k8s"
	defaultK8sDebounce = 150 * time.Millisecond
	k8sPollInterval    = 50 * time.Millisecond
)

var (
	_ spi.ConfigSource = (*K8sSource)(nil)
	_ host.Component   = (*K8sSource)(nil)
	_ host.Starter     = (*K8sSource)(nil)
	_ host.Stopper     = (*K8sSource)(nil)
)

type k8sConfig struct {
	name     string
	dir      string
	file     string
	format   spi.ConfigFormat
	maxBytes int64
	debounce time.Duration
	onError  func(error)
}

// K8sOption configures a Kubernetes ConfigMap/Secret volume ConfigSource.
type K8sOption func(*k8sConfig) error

// WithK8sName overrides the source name reported by Name().
func WithK8sName(name string) K8sOption {
	return func(c *k8sConfig) error {
		if strings.TrimSpace(name) == "" {
			return errors.New("yaml: k8s source name must be non-empty")
		}
		c.name = name
		return nil
	}
}

// WithK8sMountDir sets the kubelet-mounted ConfigMap or Secret directory.
func WithK8sMountDir(dir string) K8sOption {
	return func(c *k8sConfig) error {
		if strings.TrimSpace(dir) == "" {
			return errors.New("yaml: k8s mount directory must be non-empty")
		}
		c.dir = dir
		return nil
	}
}

// WithK8sFile sets the clean local file path relative to the mount directory.
func WithK8sFile(relPath string) K8sOption {
	return func(c *k8sConfig) error {
		if !filepath.IsLocal(relPath) || filepath.Clean(relPath) != relPath || relPath == "." {
			return fmt.Errorf("yaml: k8s file path %q must be a clean local path", relPath)
		}
		c.file = relPath
		return nil
	}
}

// WithK8sFormat explicitly sets the event payload format (FormatJSON or FormatYAML).
func WithK8sFormat(f spi.ConfigFormat) K8sOption {
	return func(c *k8sConfig) error {
		if f != spi.FormatJSON && f != spi.FormatYAML {
			return fmt.Errorf("yaml: unsupported k8s config format %d", f)
		}
		c.format = f
		return nil
	}
}

// WithK8sMaxBytes bounds the maximum file size read from the mounted volume.
func WithK8sMaxBytes(n int64) K8sOption {
	return func(c *k8sConfig) error {
		if n <= 0 {
			return errors.New("yaml: k8s max bytes must be positive")
		}
		c.maxBytes = n
		return nil
	}
}

// WithK8sDebounce configures the quiet period before publishing rotated volume updates.
func WithK8sDebounce(d time.Duration) K8sOption {
	return func(c *k8sConfig) error {
		if d < 0 {
			return errors.New("yaml: k8s debounce must be >= 0")
		}
		c.debounce = d
		return nil
	}
}

// WithK8sOnError installs a callback invoked on watch or reload errors.
func WithK8sOnError(fn func(error)) K8sOption {
	return func(c *k8sConfig) error {
		if fn == nil {
			return errors.New("yaml: k8s onError callback must not be nil")
		}
		c.onError = fn
		return nil
	}
}

// K8sSource reads ConfigMaps and Secrets mounted by kubelet. It watches the mount
// directory, pins one generation via os.OpenRoot per read, normalizes YAML to
// canonical spi.FormatJSON, and never calls the Kubernetes API.
type K8sSource struct {
	cfg     k8sConfig
	mu      sync.Mutex
	wg      sync.WaitGroup
	last    string
	cancel  context.CancelFunc
	done    chan struct{}
	stopped bool
}

// NewK8sSource creates a validated ConfigSource for kubelet-mounted atomic symlink volumes.
func NewK8sSource(opts ...K8sOption) (*K8sSource, error) {
	c := k8sConfig{
		name:     defaultK8sName,
		maxBytes: defaultMaxBytes,
		debounce: defaultK8sDebounce,
		onError:  func(err error) { slog.Error("yaml: k8s reload failed", "error", err) },
	}
	for i, opt := range opts {
		if opt == nil {
			return nil, fmt.Errorf("yaml: k8s option[%d] is nil", i)
		}
		if err := opt(&c); err != nil {
			return nil, err
		}
	}
	if strings.TrimSpace(c.dir) == "" {
		return nil, errors.New("yaml: k8s mount directory is required")
	}
	if c.file == "" {
		return nil, errors.New("yaml: k8s file path is required")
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
		return nil, errors.New("yaml: unsupported k8s config format")
	}
	dir, err := filepath.Abs(c.dir)
	if err != nil {
		return nil, fmt.Errorf("yaml: resolve k8s mount dir: %w", err)
	}
	c.dir = dir
	return &K8sSource{cfg: c}, nil
}

// Name returns the configured source name.
func (s *K8sSource) Name() string { return s.cfg.name }

// OnStart verifies the mounted configuration file is readable.
func (s *K8sSource) OnStart(ctx context.Context) error { return s.Health(ctx) }

// Health checks that the mounted configuration file can be read and stays within bounds.
func (s *K8sSource) Health(ctx context.Context) error {
	_, err := s.Load(ctx)
	return err
}

// OnStop cancels any active watch loop and waits for exit bounded by ctx.
func (s *K8sSource) OnStop(ctx context.Context) error {
	if ctx == nil {
		return errors.New("yaml: k8s OnStop requires non-nil context")
	}
	s.mu.Lock()
	s.stopped = true
	done := s.done
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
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

// snapshot pins the generation directory strictly through os.Root so no symlink
// lookup escapes the mount root or crosses generations during a single read.
func (c k8sConfig) snapshot() ([]byte, error) {
	root, err := os.OpenRoot(c.dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat("..data")
	switch {
	case errors.Is(err, os.ErrNotExist):
		return c.read(root)
	case err != nil:
		return nil, err
	case info.Mode()&os.ModeSymlink == 0:
		return nil, errors.New("yaml: k8s ..data must be a symlink")
	}
	name, err := root.Readlink("..data")
	if err != nil {
		return nil, err
	}
	if !filepath.IsLocal(name) || name == "." || filepath.Base(name) != name {
		return nil, errors.New("yaml: k8s generation must be a direct subdirectory")
	}
	dirInfo, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !dirInfo.IsDir() {
		return nil, errors.New("yaml: k8s generation must be a real directory")
	}
	gen, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = gen.Close() }()
	return c.read(gen)
}

func (c k8sConfig) read(root *os.Root) ([]byte, error) {
	data, err := readRegularFile(root, c.file, c.maxBytes)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return []byte("{}"), nil
	}
	switch c.format {
	case spi.FormatYAML:
		return decodeToJSON(data, c.maxBytes)
	case spi.FormatJSON:
		if !json.Valid(data) {
			return nil, errors.New("yaml: k8s invalid JSON snapshot")
		}
		return data, nil
	default:
		return nil, fmt.Errorf("yaml: unsupported k8s config format %d", c.format)
	}
}

// Load reads one consistent snapshot from the mounted volume as canonical
// spi.FormatJSON. Empty or whitespace-only files yield "{}".
func (s *K8sSource) Load(ctx context.Context) (spi.ConfigEvent, error) {
	var ev spi.ConfigEvent
	if ctx == nil {
		return ev, errors.New("yaml: k8s Load requires non-nil context")
	}
	if err := ctx.Err(); err != nil {
		return ev, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped {
		return ev, errors.New("yaml: k8s source stopped")
	}
	data, err := s.cfg.snapshot()
	if err != nil {
		return ev, fmt.Errorf("yaml: k8s read snapshot: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return ev, err
	}
	sum := sha256.Sum256(data)
	s.last = hex.EncodeToString(sum[:])
	return spi.ConfigEvent{Data: data, Format: spi.FormatJSON, Version: s.last}, nil
}

// Watch monitors the mount directory for atomic ..data rotations or direct file writes.
// Watch can be restarted after ctx cancellation as long as OnStop has not been called.
func (s *K8sSource) Watch(ctx context.Context) (<-chan spi.ConfigEvent, error) {
	if ctx == nil {
		return nil, errors.New("yaml: k8s Watch requires non-nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopped || s.cancel != nil {
		return nil, errors.New("yaml: k8s source stopped or already watching")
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
	done := make(chan struct{})
	last := s.last
	s.cancel = cancel
	s.done = done
	s.wg.Go(func() {
		defer func() {
			if rec := recover(); rec != nil {
				slog.ErrorContext(watchCtx, "yaml: k8s watch panic", "panic", rec)
			}
		}()
		s.watch(watchCtx, cancel, done, w, out, last)
	})
	return out, nil
}

func (s *K8sSource) watch(
	ctx context.Context,
	cancel context.CancelFunc,
	done chan struct{},
	w *fsnotify.Watcher,
	out chan spi.ConfigEvent,
	last string,
) {
	defer func() {
		cancel()
		_ = w.Close()
		s.mu.Lock()
		s.cancel = nil
		s.mu.Unlock()
		close(out)
		close(done)
	}()
	defer func() {
		if rec := recover(); rec != nil {
			slog.ErrorContext(ctx, "yaml: k8s watch panic", "panic", rec)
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
	// Periodically poll ..data inode on all OSes as a fallback when filesystem
	// event backends coalesce atomic symlink replacements.
	ticker := time.NewTicker(k8sPollInterval)
	defer ticker.Stop()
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
		case <-ticker.C:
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
			select {
			case out <- ev:
			case <-ctx.Done():
				return
			}
		}
	}
}

func (s *K8sSource) report(err error) {
	defer func() {
		if recover() != nil {
			slog.Error("yaml: k8s error callback panicked")
		}
	}()
	s.cfg.onError(err)
}
