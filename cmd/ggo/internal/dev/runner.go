package dev

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

type StatusReport struct {
	Project    string            `json:"project"`
	Containers map[string]string `json:"containers"`
	Services   map[string]int    `json:"services"`
}

func lock(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) }

func (r *Runner) Status(ctx context.Context) (StatusReport, error) {
	out := StatusReport{r.cfg.Project, map[string]string{}, map[string]int{}}
	live, err := r.current(ctx)
	if err != nil {
		return out, err
	}
	for k, i := range live {
		out.Containers[k] = i.State
	}
	f, err := r.private(".state", os.O_RDONLY)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	defer f.Close()
	if err = lock(f); errors.Is(err, syscall.EWOULDBLOCK) {
		err = json.NewDecoder(io.NewSectionReader(f, 1, 1<<20)).Decode(&out.Services)
		if errors.Is(err, io.EOF) {
			err = nil
		}
	}
	return out, err
}

// Down asks the lock owner to signal its own process groups. The
// first byte is a stop request, followed by a read-only snapshot of their PIDs.
func (r *Runner) Down(ctx context.Context, removeContainers bool) error {
	f, err := r.private(".state", os.O_CREATE|os.O_RDWR)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = lock(f); errors.Is(err, syscall.EWOULDBLOCK) {
		if _, err = f.WriteAt([]byte{1}, 0); err != nil {
			return err
		}
		err = retry(ctx, r.timeout+5*time.Second, func(context.Context) bool { return lock(f) == nil })
	}
	if err != nil || !removeContainers {
		return err
	}
	live, err := r.current(ctx)
	for _, i := range live {
		err = errors.Join(err, r.remove(ctx, i))
	}
	return err
}

type process struct {
	stamp string
	stop  context.CancelFunc
	done  chan struct{}
}

func (r *Runner) Run(parent context.Context) error {
	f, err := r.private(".state", os.O_CREATE|os.O_RDWR)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := lock(f); err != nil {
		return fmt.Errorf("project already active: %w", err)
	}
	if _, err = f.WriteAt([]byte("\x00{}"), 0); err != nil {
		return err
	}
	if err = f.Truncate(3); err != nil {
		return err
	}
	root, err := os.OpenRoot(r.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	bin, err := os.MkdirTemp("", "ggo-dev-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(bin)
	ctx, cancel := context.WithCancelCause(parent)
	var wg sync.WaitGroup
	defer func() { cancel(nil); wg.Wait() }()
	supervise := func(fn func()) {
		wg.Go(func() {
			defer func() {
				if recover() != nil {
					cancel(errors.New("supervisor panic"))
				}
			}()
			fn()
		})
	}
	supervise(func() {
		var b [1]byte
		for ctx.Err() == nil {
			if _, err := f.ReadAt(b[:], 0); err != nil || b[0] != 0 {
				cancel(err)
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	})
	if err := r.ensure(ctx); err != nil {
		return err
	}
	running, pids := map[string]process{}, map[string]int{}
	for ctx.Err() == nil {
		for _, s := range r.cfg.Services {
			stamp, err := fingerprint(root.FS(), s.Watch)
			if err != nil {
				return err
			}
			if old, ok := running[s.Name]; ok {
				if old.stamp == stamp {
					continue
				}
				old.stop()
				<-old.done
			}
			dir, exe := filepath.Join(r.dir, s.Dir), filepath.Join(bin, s.Name)
			buildErr := &lines{r: r, name: s.Name, out: r.err}
			build := exec.CommandContext(ctx, "go", "build", "-o", exe, "--", ".")
			build.Dir, build.Stderr = dir, buildErr
			if err := build.Run(); err != nil {
				buildErr.Flush()
				return fmt.Errorf("build %s: %w", s.Name, err)
			}
			buildErr.Flush()
			child, stop := context.WithCancel(ctx)
			cmd := exec.CommandContext(child, exe, s.Args...)
			cmd.Dir, cmd.SysProcAttr = dir, &syscall.SysProcAttr{Setpgid: true}
			stdoutW, stderrW := &lines{r: r, name: s.Name, out: r.out}, &lines{r: r, name: s.Name, out: r.err}
			cmd.Stdout, cmd.Stderr = stdoutW, stderrW
			cmd.Env = append(append(cmd.Environ(), envList(s.Env)...), r.serviceEnv(s)...)
			cmd.Env = append(cmd.Env, "GGO_DEV_TRACE_INSPECT=1", "OTEL_SERVICE_NAME="+s.Name, "GGO_DEV_HTTP_ADDR="+address(s.HTTPPort), "GGO_DEV_ADMIN_ADDR="+address(s.AdminPort))
			cmd.Cancel = func() error {
				pg := -cmd.Process.Pid
				if err := syscall.Kill(pg, syscall.SIGTERM); err != nil {
					return err
				}
				if retry(context.WithoutCancel(child), r.timeout, func(context.Context) bool { return syscall.Kill(pg, 0) == syscall.ESRCH }) != nil {
					return syscall.Kill(pg, syscall.SIGKILL)
				}
				return nil
			}
			cmd.WaitDelay = time.Second
			if err := cmd.Start(); err != nil {
				stop()
				return err
			}
			done := make(chan struct{})
			supervise(func() {
				defer close(done)
				err := cmd.Wait()
				stdoutW.Flush()
				stderrW.Flush()
				if child.Err() == nil {
					_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
					cancel(fmt.Errorf("%s exited: %v", s.Name, err))
				}
			})
			running[s.Name] = process{stamp, stop, done}
			pids[s.Name] = cmd.Process.Pid
			data, _ := json.Marshal(pids)
			if _, err = f.WriteAt(data, 1); err != nil {
				return err
			}
			if err = f.Truncate(1 + int64(len(data))); err != nil {
				return err
			}
			if s.ReadyURL != "" {
				client := http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
				err := retry(ctx, 30*time.Second, func(ctx context.Context) bool {
					req, _ := http.NewRequestWithContext(ctx, "GET", s.ReadyURL, nil)
					res, err := client.Do(req)
					return err == nil && res.Body.Close() == nil && res.StatusCode/100 == 2
				})
				if err != nil {
					return fmt.Errorf("%s readiness: %w", s.Name, err)
				}
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
	return context.Cause(ctx)
}

func fingerprint(root fs.FS, paths []string) (string, error) {
	h := sha256.New()
	for _, name := range paths {
		err := fs.WalkDir(root, filepath.Clean(name), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			fi, err := d.Info()
			if err == nil {
				fmt.Fprint(h, path, fi.Size(), fi.ModTime().UnixNano())
			}
			return err
		})
		if err != nil {
			return "", err
		}
	}
	return string(h.Sum(nil)), nil
}

type lines struct {
	r             *Runner
	name, partial string
	out           io.Writer
}

func (w *lines) emit() error {
	line := w.partial
	w.partial = ""
	if len(line) > 4096 {
		line = "[line truncated]"
	}
	for _, v := range w.r.secrets {
		line = strings.ReplaceAll(line, v, "[redacted]")
	}
	w.r.logs.Lock()
	_, err := fmt.Fprintf(w.out, "[%s] %s\n", w.name, line)
	w.r.logs.Unlock()
	return err
}

func (w *lines) Flush() {
	if w.partial != "" {
		_ = w.emit()
	}
}

func (w *lines) Write(p []byte) (int, error) {
	for s := string(p); s != ""; {
		text, tail, end := strings.Cut(s, "\n")
		s = tail
		if len(w.partial) <= 4096 {
			w.partial += text[:min(len(text), 4097)]
		}
		if !end {
			continue
		}
		if err := w.emit(); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}
