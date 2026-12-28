// Package dev supervises local Go services and their rootless Podman dependencies.
package dev

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"go.yaml.in/yaml/v3"
)

type Config struct {
	Version   int                `yaml:"version"`
	Project   string             `yaml:"project"`
	Dashboard DashboardSpec      `yaml:"dashboard"`
	Deps      map[string]DepSpec `yaml:"deps"`
	Services  []ServiceSpec      `yaml:"services"`
}

type DashboardSpec struct {
	Enabled      bool   `yaml:"enabled"`
	Image        string `yaml:"image"`
	BindHost     string `yaml:"bind_host"` // 仅允许 127.0.0.1 / ::1 / localhost
	UIPort       int    `yaml:"ui_port"`
	OTLPGRPCPort int    `yaml:"otlp_grpc_port"`
	OTLPHTTPPort int    `yaml:"otlp_http_port"`
}

type DepSpec struct {
	Enabled     *bool             `yaml:"enabled,omitempty"`
	Image       string            `yaml:"image"`
	Port        int               `yaml:"port"`
	Args        []string          `yaml:"args,omitempty"`
	Env         map[string]string `yaml:"env,omitempty"`
	Healthcheck []string          `yaml:"healthcheck,omitempty"`
}

type ServiceSpec struct {
	Name      string            `yaml:"name"`
	Dir       string            `yaml:"dir"`
	Args      []string          `yaml:"args,omitempty"`
	HTTPPort  int               `yaml:"http_port"`
	AdminPort int               `yaml:"admin_port"`
	DependsOn []string          `yaml:"depends_on,omitempty"`
	ReadyURL  string            `yaml:"ready_url,omitempty"`
	Env       map[string]string `yaml:"env,omitempty"`
	Watch     []string          `yaml:"watch,omitempty"`
}
type options struct {
	path, bin string
	timeout   time.Duration
	out, err  io.Writer
}

type Option func(*options) error

func WithConfigPath(path string) Option {
	return func(o *options) error { o.path = path; return nil }
}
func WithPodmanBin(bin string) Option {
	return func(o *options) error { o.bin = bin; return nil }
}
func WithShutdownTimeout(d time.Duration) Option {
	return func(o *options) error { o.timeout = d; return nil }
}
func WithOutput(stdout, stderr io.Writer) Option {
	return func(o *options) error { o.out, o.err = stdout, stderr; return nil }
}

type Runner struct {
	options
	cfg          Config
	dir, dirHash string
	key          string
	ports        map[int]string
	deps         map[string]container
	env          map[string]string
	depEnv       map[string]map[string]string
	secrets      []string
	logs         sync.Mutex
}

type container struct {
	DepSpec
	name, hash, bindHost string
	ports                map[int]int
}

func NewRunner(ctx context.Context, opts ...Option) (*Runner, error) {
	r := &Runner{options: options{"ggo.dev.yaml", "podman", 10 * time.Second, os.Stdout, os.Stderr},
		ports: map[int]string{}, deps: map[string]container{}, env: map[string]string{}, depEnv: map[string]map[string]string{}}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("nil option")
		}
		if err := opt(&r.options); err != nil {
			return nil, err
		}
	}
	if r.timeout <= 0 || r.out == nil || r.err == nil {
		return nil, errors.New("invalid runner options")
	}
	var err error
	r.bin, err = exec.LookPath(r.bin)
	if err != nil {
		return nil, err
	}
	path, err := filepath.Abs(r.path)
	if err != nil {
		return nil, err
	}
	r.dir = filepath.Dir(path)
	root, err := os.OpenRoot(r.dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	raw, err := readLocal(root, filepath.Base(path))
	if err != nil {
		return nil, err
	}
	r.cfg.Dashboard = DashboardSpec{true, "mcr.microsoft.com/dotnet/aspire-dashboard:9.5", "127.0.0.1", 18888, 4317, 4318}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if dec.Decode(&r.cfg) != nil || dec.Decode(new(any)) != io.EOF || r.cfg.Version != 1 {
		return nil, errors.New("invalid ggo.dev.yaml v1")
	}
	r.dirHash = fmt.Sprintf("%.4x", sha256.Sum256([]byte(r.dir)))
	r.key = fmt.Sprintf("ggo-dev-%d-%.16x", os.Getuid(), sha256.Sum256([]byte(r.dir+"/"+r.cfg.Project)))
	if err := r.configure(root); err != nil {
		return nil, err
	}
	out, err := r.pod(ctx, nil, "info", "--format", "{{.Host.Security.Rootless}}")
	if err != nil || strings.TrimSpace(string(out)) != "true" {
		return nil, fmt.Errorf("rootless podman required: %v", err)
	}
	return r, nil
}

func readLocal(root *os.Root, name string) ([]byte, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() || fi.Size() > 1<<20 {
		return nil, errors.New("expected regular configuration file up to 1 MiB")
	}
	return io.ReadAll(io.LimitReader(f, 1<<20))
}

func (r *Runner) private(suffix string, flags int) (*os.File, error) {
	root, err := os.OpenRoot(os.TempDir())
	if err != nil {
		return nil, err
	}
	defer root.Close()
	f, err := root.OpenFile(r.key+suffix, flags|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0600 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Getuid()) || fi.Sys().(*syscall.Stat_t).Nlink != 1 {
		_ = f.Close()
		return nil, errors.New("insecure development state file")
	}
	return f, nil
}

func (r *Runner) password() (string, error) {
	f, err := r.private(".key", os.O_CREATE|os.O_RDWR)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if err = lock(f); err != nil {
		return "", err
	}
	raw, err := io.ReadAll(io.LimitReader(f, 128))
	if len(raw) == 0 && err == nil {
		raw = []byte(rand.Text())
		_, err = f.Write(raw)
	}
	return string(raw), err
}

func (r *Runner) configure(root *os.Root) error {
	cfg, d := r.cfg, r.cfg.Dashboard
	valid := regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$`)
	image := regexp.MustCompile(`^[\w][\w./:-]*(?::[\w][\w.-]*|@sha256:[0-9a-f]{64})$`)
	var problems []error
	require := func(ok bool, message string, args ...any) {
		if !ok {
			problems = append(problems, fmt.Errorf(message, args...))
		}
	}
	require(valid.MatchString(cfg.Project), "invalid project %q", cfg.Project)
	if d.Enabled {
		require(slices.Contains([]string{"127.0.0.1", "localhost", "::1"}, d.BindHost), "non-loopback dashboard")
	}
	raw, err := readLocal(root, ".env")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	values := map[string]string{}
	for line := range strings.Lines(string(raw)) {
		if k, v, ok := strings.Cut(strings.TrimSpace(line), "="); ok {
			values[k] = strings.Trim(v, "\"'")
		}
	}
	secret := regexp.MustCompile(`(?i)password|secret|token|api_key`)
	key := regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
	reserved := regexp.MustCompile(`^(?:LD_|DYLD_|CONTAINERS?_|PODMAN_|XDG_|PATH$|HOME$|TMPDIR$|(?i:https?_proxy|all_proxy)$|REGISTRY_AUTH_FILE$|DOCKER_CONFIG$|SSL_CERT_FILE$|GOCACHE$|GOFLAGS$)`)
	reference := regexp.MustCompile(`^\$(?:[[:word:]]+|\{[[:word:]]+\})$`)
	expand := func(env map[string]string) {
		for k, v := range env {
			require(key.MatchString(k) && !reserved.MatchString(k), "invalid key %q", k)
			require(!secret.MatchString(k) || reference.MatchString(v), "literal secret %q", k)
			env[k] = os.Expand(v, func(name string) string {
				field, fallback, _ := strings.Cut(name, ":-")
				if secret.MatchString(k) {
					fallback = ""
				}
				return cmp.Or(os.Getenv(field), values[field], fallback)
			})
			if secret.MatchString(k) && env[k] != "" {
				r.secrets = append(r.secrets, env[k])
			}
		}
	}
	add := func(name string, port int) {
		require(port > 0 && port <= 65535 && r.ports[port] == "", "invalid or duplicate port %d", port)
		r.ports[port] = name
	}
	if d.Enabled {
		r.env["OTEL_EXPORTER_OTLP_ENDPOINT"] = "http://" + address(d.OTLPHTTPPort)
		require(d.UIPort != d.OTLPHTTPPort && d.UIPort != d.OTLPGRPCPort && d.OTLPHTTPPort != d.OTLPGRPCPort, "duplicate dashboard port")
		r.deps["dashboard"] = container{DepSpec: DepSpec{Image: d.Image, Port: d.UIPort, Env: map[string]string{"DOTNET_DASHBOARD_UNSECURED_ALLOW_ANONYMOUS": "true"}}, bindHost: d.BindHost, ports: map[int]int{d.UIPort: 18888, d.OTLPGRPCPort: 18889, d.OTLPHTTPPort: 18890}}
	}
	for name, dep := range cfg.Deps {
		dest := map[string]int{"postgres": 5432, "redis": 6379, "nats": 4222, "nacos": 8848}[name]
		require(dest != 0, "unsupported dependency %q", name)
		if dep.Enabled != nil && !*dep.Enabled {
			continue
		}

		expand(dep.Env)
		if name == "postgres" {
			env := map[string]string{"POSTGRES_USER": "ggo", "POSTGRES_DB": "ggo_dev"}
			maps.Copy(env, dep.Env)
			dep.Env = env
			pass := cmp.Or(env["POSTGRES_PASSWORD"], os.Getenv("GGO_DEV_PG_PASSWORD"), values["GGO_DEV_PG_PASSWORD"])
			if pass == "" {
				pass, err = r.password()
				if err != nil {
					return err
				}
			}
			env["POSTGRES_PASSWORD"] = pass
			db := url.URL{Scheme: "postgres", Host: address(dep.Port), Path: env["POSTGRES_DB"], User: url.UserPassword(env["POSTGRES_USER"], pass), RawQuery: "sslmode=disable"}
			r.depEnv[name] = map[string]string{"DATABASE_URL": db.String()}
			r.secrets = append(r.secrets, pass, db.User.String())
		} else if name == "nats" {
			r.depEnv[name] = map[string]string{"NATS_URL": "nats://" + address(dep.Port)}
		} else {
			r.env[strings.ToUpper(name)+"_ADDR"] = address(dep.Port)
		}
		r.deps[name] = container{DepSpec: dep, bindHost: "127.0.0.1", ports: map[int]int{dep.Port: dest}}
	}
	for name, c := range r.deps {
		require(image.MatchString(c.Image) && !strings.HasSuffix(c.Image, ":latest"), "%s must pin image version", name)
		for p := range c.ports {
			add(name, p)
		}
		c.name = "ggo-" + cfg.Project + "-" + name + "-" + r.dirHash
		data, _ := json.Marshal([]any{c.Image, c.Args, c.Env, c.ports, c.bindHost})
		c.hash = fmt.Sprintf("%.8x", sha256.Sum256(data))
		r.deps[name] = c
	}
	seen := map[string]bool{}
	for _, s := range cfg.Services {
		require(valid.MatchString(s.Name) && !seen[s.Name] && r.deps[s.Name].name == "", "invalid or duplicate service %q", s.Name)
		seen[s.Name] = true
		add(s.Name, s.HTTPPort)
		add(s.Name, s.AdminPort)
		for _, name := range s.DependsOn {
			require(r.deps[name].name != "", "missing dependency %s", name)
		}
		for _, name := range append([]string{s.Dir}, s.Watch...) {
			fi, err := root.Stat(name)
			require(err == nil && filepath.IsLocal(name) && (name != s.Dir || fi.IsDir()), "invalid path %q", name)
		}
		if s.ReadyURL != "" {
			u, err := url.Parse(s.ReadyURL)
			require(err == nil && u.User == nil && u.Scheme == "http" && slices.Contains([]string{address(s.HTTPPort), address(s.AdminPort)}, u.Host), "ready_url must use a service loopback address")
		}
		expand(s.Env)
	}
	return errors.Join(problems...)
}

func (r *Runner) serviceEnv(s ServiceSpec) []string {
	merged := maps.Clone(r.env)
	for _, dep := range s.DependsOn {
		maps.Copy(merged, r.depEnv[dep])
	}
	return envList(merged)
}

func address(port int) string { return fmt.Sprintf("127.0.0.1:%d", port) }

func envList(env map[string]string) []string {
	var vars []string
	for k, v := range env {
		vars = append(vars, k+"="+v)
	}
	return vars
}
