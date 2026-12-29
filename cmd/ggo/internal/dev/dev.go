// Package dev generates deterministic Compose files and wraps rootless Podman Compose.
package dev

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"go.yaml.in/yaml/v3"
)

// ComposeFile is the generated Compose file name beside ggo.dev.yaml.
const ComposeFile = "compose.yaml"

var (
	nameRe     = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,62}$`)
	imagePinRe = regexp.MustCompile(`^[\w][\w./:-]*(?::[\w][\w.-]*|@sha256:[0-9a-f]{64})$`)
	envKeyRe   = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
	envRefRe   = regexp.MustCompile(`^\$(?:[a-zA-Z_][a-zA-Z0-9_]*|\{[a-zA-Z_][a-zA-Z0-9_]*\})$`)
	secretRe   = regexp.MustCompile(`(?i)password|secret|token|api_key|database_url|dsn|private_key|jwt_key|credential`)
	reservedRe = regexp.MustCompile(`^(?:LD_|DYLD_|CONTAINERS?_|PODMAN_|XDG_|PATH$|HOME$|TMPDIR$|` +
		`(?i:https?_proxy|all_proxy|no_proxy)$|REGISTRY_AUTH_FILE$|DOCKER_CONFIG$|SSL_CERT_FILE$|SSL_CERT_DIR$|` +
		`GOCACHE$|GOFLAGS$|GOPATH$|GOMODCACHE$|GOROOT$|GOTOOLCHAIN$|GOPROXY$|CGO_ENABLED$|CC$)`)
)

func depPort(name string) int {
	switch name {
	case "postgres":
		return 5432
	case "redis":
		return 6379
	case "nats":
		return 4222
	case "nacos":
		return 8848
	default:
		return 0
	}
}

// Config defines local development dependencies in ggo.dev.yaml v1.
type Config struct {
	Version   int                `yaml:"version"`
	Project   string             `yaml:"project"`
	Dashboard DashboardSpec      `yaml:"dashboard"`
	Deps      map[string]DepSpec `yaml:"deps"`
	Services  []ServiceSpec      `yaml:"services,omitempty"`
}

// DashboardSpec configures the local Aspire OTLP dashboard container.
type DashboardSpec struct {
	Enabled      bool   `yaml:"enabled"`
	Image        string `yaml:"image"`
	BindHost     string `yaml:"bind_host"`
	UIPort       int    `yaml:"ui_port"`
	OTLPGRPCPort int    `yaml:"otlp_grpc_port"`
	OTLPHTTPPort int    `yaml:"otlp_http_port"`
}

// DepSpec configures a pinned local dependency container.
type DepSpec struct {
	Enabled     *bool             `yaml:"enabled,omitempty"`
	Image       string            `yaml:"image"`
	Port        int               `yaml:"port"`
	Args        []string          `yaml:"args,omitempty"`
	Env         map[string]string `yaml:"env,omitempty"`
	Healthcheck []string          `yaml:"healthcheck,omitempty"`
}

// ServiceSpec holds optional service metadata validated alongside dependencies.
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

// StatusReport summarizes containers reported by podman compose ps.
type StatusReport struct {
	Project    string            `json:"project"`
	Containers map[string]string `json:"containers"`
}

// Option configures a Runner.
type Option func(*Runner) error

// WithConfigPath sets the path to ggo.dev.yaml.
func WithConfigPath(path string) Option {
	return func(r *Runner) error {
		if strings.TrimSpace(path) == "" {
			return errors.New("config path must not be empty")
		}
		r.path = path
		return nil
	}
}

// WithPodmanBin overrides the podman executable path or name.
func WithPodmanBin(bin string) Option {
	return func(r *Runner) error {
		if strings.TrimSpace(bin) == "" {
			return errors.New("podman binary must not be empty")
		}
		r.bin = bin
		return nil
	}
}

// Runner renders compose.yaml and invokes rootless podman compose.
type Runner struct {
	path, bin, dir string
	cfg            Config
	deps           map[string]composeService
	env, dotEnv    map[string]string
}

type composeSpec struct {
	Name     string                    `yaml:"name"`
	Services map[string]composeService `yaml:"services"`
}

type composeService struct {
	Image       string              `yaml:"image"`
	Command     []string            `yaml:"command,omitempty"`
	Ports       []string            `yaml:"ports,omitempty"`
	Environment map[string]string   `yaml:"environment,omitempty"`
	Healthcheck *composeHealthcheck `yaml:"healthcheck,omitempty"`
}

type composeHealthcheck struct {
	Test []string `yaml:"test"`
}

// Load validates ggo.dev.yaml and .env without requiring podman in PATH.
func Load(opts ...Option) (*Runner, error) {
	r := &Runner{path: "ggo.dev.yaml", bin: "podman", deps: map[string]composeService{}, env: map[string]string{}}
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("nil option")
		}
		if err := opt(r); err != nil {
			return nil, err
		}
	}
	abs, err := filepath.Abs(r.path)
	if err != nil {
		return nil, err
	}
	r.dir = filepath.Dir(abs)
	root, err := os.OpenRoot(r.dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	raw, err := readLocal(root, filepath.Base(abs))
	if err != nil {
		return nil, err
	}
	r.cfg.Dashboard = DashboardSpec{true, "mcr.microsoft.com/dotnet/aspire-dashboard:9.5", "127.0.0.1", 18888, 4317, 4318}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if dec.Decode(&r.cfg) != nil || !errors.Is(dec.Decode(new(any)), io.EOF) || r.cfg.Version != 1 {
		return nil, errors.New("invalid ggo.dev.yaml v1")
	}
	dotRaw, err := readLocal(root, ".env")
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if r.dotEnv, err = parseDotEnv(dotRaw); err != nil {
		return nil, err
	}
	if err := r.validate(root); err != nil {
		return nil, err
	}
	return r, nil
}

// New validates ggo.dev.yaml and verifies rootless Podman is available.
func New(ctx context.Context, opts ...Option) (*Runner, error) {
	r, err := Load(opts...)
	if err != nil {
		return nil, err
	}
	if r.bin, err = exec.LookPath(r.bin); err != nil {
		return nil, err
	}
	out, err := r.pod(ctx, "info", "--format", "{{.Host.Security.Rootless}}")
	if err != nil {
		return nil, fmt.Errorf("rootless podman required: %w", err)
	}
	if strings.TrimSpace(string(out)) != "true" {
		return nil, errors.New("rootless podman required")
	}
	return r, nil
}

// Project returns the configured project name.
func (r *Runner) Project() string { return r.cfg.Project }

// Env returns derived global environment hints such as OTEL_EXPORTER_OTLP_ENDPOINT.
func (r *Runner) Env() map[string]string { return maps.Clone(r.env) }

// ComposeYAML renders the deterministic compose.yaml bytes.
func (r *Runner) ComposeYAML() ([]byte, error) {
	return yaml.Marshal(composeSpec{Name: r.cfg.Project, Services: r.deps})
}

// WriteCompose atomically writes compose.yaml beside ggo.dev.yaml using os.OpenRoot.
func (r *Runner) WriteCompose() ([]byte, error) {
	data, err := r.ComposeYAML()
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(r.dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	if fi, err := root.Lstat(ComposeFile); err == nil && !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s must be a regular file", ComposeFile)
	}
	tmp := ".ggo-compose-" + rand.Text() + ".yaml"
	defer func() { _ = root.Remove(tmp) }()
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_WRONLY|os.O_EXCL|syscall.O_NOFOLLOW, 0o644)
	if err != nil {
		return nil, err
	}
	_, werr := f.Write(data)
	if err := errors.Join(werr, f.Close()); err != nil {
		return nil, err
	}
	if err := root.Rename(tmp, ComposeFile); err != nil {
		return nil, err
	}
	return data, nil
}

// Up writes compose.yaml and starts services via podman compose up -d.
func (r *Runner) Up(ctx context.Context) error {
	if _, err := r.WriteCompose(); err != nil {
		return err
	}
	_, err := r.pod(ctx, "compose", "-p", r.cfg.Project, "-f", ComposeFile, "up", "-d")
	return err
}

// Down stops services via podman compose down when compose.yaml exists.
func (r *Runner) Down(ctx context.Context) error {
	if ok, err := r.hasComposeFile(); err != nil || !ok {
		return err
	}
	_, err := r.pod(ctx, "compose", "-p", r.cfg.Project, "-f", ComposeFile, "down")
	return err
}

// Status queries container states from podman compose ps --format json.
func (r *Runner) Status(ctx context.Context) (StatusReport, error) {
	rep := StatusReport{Project: r.cfg.Project, Containers: map[string]string{}}
	if ok, err := r.hasComposeFile(); err != nil || !ok {
		return rep, err
	}
	raw, err := r.pod(ctx, "compose", "-p", r.cfg.Project, "-f", ComposeFile, "ps", "--format", "json")
	if err != nil {
		return rep, err
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("[]")) {
		return rep, nil
	}
	type row struct{ Service, Name, State string }
	var rows []row
	if json.Unmarshal(trimmed, &rows) != nil {
		for line := range bytes.Lines(trimmed) {
			if line = bytes.TrimSpace(line); len(line) == 0 {
				continue
			}
			var item row
			if err := json.Unmarshal(line, &item); err != nil {
				return rep, fmt.Errorf("parse compose ps: %w", err)
			}
			rows = append(rows, item)
		}
	}
	for _, item := range rows {
		if k := cmp.Or(item.Service, item.Name); k != "" {
			rep.Containers[k] = item.State
		}
	}
	return rep, nil
}

func (r *Runner) validate(root *os.Root) error {
	var problems []error
	require := func(ok bool, format string, args ...any) {
		if !ok {
			problems = append(problems, fmt.Errorf(format, args...))
		}
	}
	require(nameRe.MatchString(r.cfg.Project), "invalid project %q", r.cfg.Project)
	ports := map[int]string{}
	addPort := func(owner string, port int) {
		require(port > 0 && port <= 65535 && ports[port] == "", "invalid or duplicate port %d", port)
		ports[port] = owner
	}
	checkEnv := func(env map[string]string) map[string]string {
		out := make(map[string]string, len(env))
		for k, v := range env {
			require(envKeyRe.MatchString(k) && !reservedRe.MatchString(k), "invalid or reserved env key %q", k)
			if secretRe.MatchString(k) {
				require(envRefRe.MatchString(v), "literal secret %q", k)
				out[k] = "${" + strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(v, "$"), "{"), "}") + "}"
				continue
			}
			out[k] = os.Expand(v, func(name string) string {
				f, fb, _ := strings.Cut(name, ":-")
				return cmp.Or(os.Getenv(f), r.dotEnv[f], fb)
			})
		}
		return out
	}
	pin := func(name, img string) {
		require(imagePinRe.MatchString(img) && !strings.HasSuffix(img, ":latest"), "%s must pin image version", name)
	}
	if d := r.cfg.Dashboard; d.Enabled {
		require(slices.Contains([]string{"127.0.0.1", "localhost", "::1"}, d.BindHost), "non-loopback dashboard")
		require(d.UIPort != d.OTLPHTTPPort && d.UIPort != d.OTLPGRPCPort && d.OTLPHTTPPort != d.OTLPGRPCPort,
			"duplicate dashboard port")
		pin("dashboard", d.Image)
		addPort("dashboard", d.UIPort)
		addPort("dashboard", d.OTLPGRPCPort)
		addPort("dashboard", d.OTLPHTTPPort)
		r.env["OTEL_EXPORTER_OTLP_ENDPOINT"] = "http://" + net.JoinHostPort(d.BindHost, strconv.Itoa(d.OTLPHTTPPort))
		pm := map[int]int{d.UIPort: 18888, d.OTLPGRPCPort: 18889, d.OTLPHTTPPort: 18890}
		ps := make([]string, 0, len(pm))
		for _, hp := range slices.Sorted(maps.Keys(pm)) {
			ps = append(ps, fmt.Sprintf("%s:%d", net.JoinHostPort(d.BindHost, strconv.Itoa(hp)), pm[hp]))
		}
		r.deps["dashboard"] = composeService{
			Image:       d.Image,
			Ports:       ps,
			Environment: map[string]string{"DOTNET_DASHBOARD_UNSECURED_ALLOW_ANONYMOUS": "true"},
		}
	}
	for name, dep := range r.cfg.Deps {
		dest := depPort(name)
		require(dest != 0, "unsupported dependency %q", name)
		if dep.Enabled != nil && !*dep.Enabled {
			continue
		}
		pin(name, dep.Image)
		addPort(name, dep.Port)
		env := checkEnv(dep.Env)
		if name == "postgres" {
			merged := map[string]string{
				"POSTGRES_USER":     "ggo",
				"POSTGRES_DB":       "ggo_dev",
				"POSTGRES_PASSWORD": "${GGO_DEV_PG_PASSWORD:?set GGO_DEV_PG_PASSWORD}",
			}
			maps.Copy(merged, env)
			env = merged
		}
		svc := composeService{
			Image:       dep.Image,
			Command:     dep.Args,
			Ports:       []string{fmt.Sprintf("%s:%d", net.JoinHostPort("127.0.0.1", strconv.Itoa(dep.Port)), dest)},
			Environment: env,
		}
		if len(dep.Healthcheck) > 0 {
			svc.Healthcheck = &composeHealthcheck{Test: append([]string{"CMD"}, dep.Healthcheck...)}
		}
		r.deps[name] = svc
	}
	seen := map[string]bool{}
	for _, s := range r.cfg.Services {
		_, dupDep := r.deps[s.Name]
		require(nameRe.MatchString(s.Name) && !seen[s.Name] && !dupDep, "invalid or duplicate service %q", s.Name)
		seen[s.Name] = true
		addPort(s.Name, s.HTTPPort)
		addPort(s.Name, s.AdminPort)
		for _, dep := range s.DependsOn {
			_, ok := r.deps[dep]
			require(ok, "missing dependency %s", dep)
		}
		for _, p := range append([]string{s.Dir}, s.Watch...) {
			fi, err := root.Stat(p)
			require(err == nil && filepath.IsLocal(p) && (p != s.Dir || fi.IsDir()), "invalid path %q", p)
		}
		if s.ReadyURL != "" {
			u, err := url.Parse(s.ReadyURL)
			ha := net.JoinHostPort("127.0.0.1", strconv.Itoa(s.HTTPPort))
			aa := net.JoinHostPort("127.0.0.1", strconv.Itoa(s.AdminPort))
			require(err == nil && u.User == nil && u.Scheme == "http" && (u.Host == ha || u.Host == aa),
				"ready_url must use a service loopback address")
		}
		_ = checkEnv(s.Env)
	}
	return errors.Join(problems...)
}

func (r *Runner) hasComposeFile() (bool, error) {
	root, err := os.OpenRoot(r.dir)
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	fi, err := root.Lstat(ComposeFile)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !fi.Mode().IsRegular() {
		return false, fmt.Errorf("%s must be a regular file", ComposeFile)
	}
	return true, nil
}

func (r *Runner) pod(ctx context.Context, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.bin, args...)
	cmd.Dir = r.dir
	env := os.Environ()
	for _, k := range slices.Sorted(maps.Keys(r.dotEnv)) {
		if _, exists := os.LookupEnv(k); !exists {
			env = append(env, k+"="+r.dotEnv[k])
		}
	}
	cmd.Env = env
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("podman %s: %w", args[0], err)
	}
	return out, nil
}

func readLocal(root *os.Root, name string) ([]byte, error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() || fi.Size() > 1<<20 {
		return nil, errors.New("expected regular configuration file up to 1 MiB")
	}
	return io.ReadAll(io.LimitReader(f, 1<<20))
}

func parseDotEnv(raw []byte) (map[string]string, error) {
	values := map[string]string{}
	for idx, line := range strings.Split(string(raw), "\n") {
		if strings.ContainsRune(line, '\r') || strings.ContainsRune(line, 0) {
			return nil, fmt.Errorf(".env line %d contains control character", idx+1)
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if rest, ok := strings.CutPrefix(trimmed, "export "); ok {
			trimmed = strings.TrimSpace(rest)
		}
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok {
			return nil, fmt.Errorf(".env line %d missing '='", idx+1)
		}
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !envKeyRe.MatchString(k) || reservedRe.MatchString(k) {
			return nil, fmt.Errorf(".env line %d invalid or reserved key %q", idx+1, k)
		}
		if len(v) > 0 && (v[0] == '"' || v[0] == '\'') {
			if len(v) < 2 || v[len(v)-1] != v[0] {
				return nil, fmt.Errorf(".env line %d mismatched quotes for %q", idx+1, k)
			}
			v = v[1 : len(v)-1]
		}
		values[k] = v
	}
	return values, nil
}
