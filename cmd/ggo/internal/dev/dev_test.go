package dev

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func writeFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
}

func readFile(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

func setupDev(t *testing.T, body string) (string, []Option) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("FAKE_DIR", dir)
	cfg := filepath.Join(dir, "ggo.dev.yaml")
	writeFile(t, cfg, "version: 1\nproject: test\n"+body, 0o600)
	fake := filepath.Join(dir, "podman")
	writeFile(t, fake, `#!/bin/sh
set -eu
cd "$FAKE_DIR"
echo "$*" >> calls
case "$1" in
  info) echo "${ROOTLESS:-true}";;
  compose)
    echo "PG=${GGO_DEV_PG_PASSWORD:-}" >> envs
    echo "TOK=${API_TOKEN:-}" >> envs
    case "$*" in
      *" ps --format json") cat ps_out 2>/dev/null || echo '[]';;
      *" up -d"|*" down") ;;
      *) exit 2;;
    esac
    ;;
  *) exit 127;;
esac
`, 0o755)
	return dir, []Option{WithConfigPath(cfg), WithPodmanBin(fake)}
}

func TestComposeIPv6AndDeterminism(t *testing.T) {
	dir, opts := setupDev(t, `dashboard:
  enabled: true
  bind_host: "::1"
  ui_port: 18888
  otlp_grpc_port: 4317
  otlp_http_port: 4318
deps:
  postgres:
    image: docker.io/library/postgres:17-alpine
    port: 15432
    healthcheck: ["pg_isready", "-U", "ggo"]
  redis:
    image: docker.io/library/redis:7.4-alpine
    port: 16379
    env:
      REDIS_SECRET: "${MY_SECRET}"
  nats:
    image: docker.io/library/nats:2.11-alpine
    port: 14222
    args: ["-js"]
  nacos:
    image: docker.io/nacos/nacos-server:v2.4.3
    port: 18848
`)
	writeFile(t, filepath.Join(dir, ".env"), "# comment line\nexport MY_SECRET=\"super-secret-value\"\n", 0o600)
	r, err := Load(opts...)
	if err != nil {
		t.Fatal(err)
	}
	if got := r.Env()["OTEL_EXPORTER_OTLP_ENDPOINT"]; got != "http://[::1]:4318" {
		t.Fatalf("OTEL endpoint = %q, want http://[::1]:4318", got)
	}
	first, err := r.WriteCompose()
	if err != nil {
		t.Fatal(err)
	}
	second, err := r.ComposeYAML()
	if err != nil {
		t.Fatal(err)
	}
	text := string(first)
	if text != string(second) {
		t.Fatal("compose.yaml output is not deterministic")
	}
	for _, want := range []string{
		`'[::1]:4317:18889'`,
		`'[::1]:4318:18890'`,
		`'[::1]:18888:18888'`,
		"127.0.0.1:15432:5432",
		"127.0.0.1:16379:6379",
		"127.0.0.1:14222:4222",
		"127.0.0.1:18848:8848",
		`REDIS_SECRET: ${MY_SECRET}`,
		`POSTGRES_PASSWORD: ${GGO_DEV_PG_PASSWORD:?set GGO_DEV_PG_PASSWORD}`,
		"pg_isready",
		"-js",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("compose.yaml missing %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "super-secret-value") {
		t.Fatalf("plaintext secret leaked into compose.yaml:\n%s", text)
	}
}

func TestSecretAndReservedEnvFilters(t *testing.T) {
	reserved := []string{
		"CONTAINER_HOST", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "PODMAN_USERNS",
		"XDG_RUNTIME_DIR", "PATH", "HOME", "TMPDIR", "HTTP_PROXY", "https_proxy",
		"ALL_PROXY", "NO_PROXY", "no_proxy", "REGISTRY_AUTH_FILE", "DOCKER_CONFIG",
		"SSL_CERT_FILE", "SSL_CERT_DIR", "GOCACHE", "GOFLAGS",
		"GOPATH", "GOMODCACHE", "GOROOT", "GOTOOLCHAIN", "GOPROXY", "CGO_ENABLED", "CC",
	}
	for _, key := range reserved {
		t.Run("reserved_"+key, func(t *testing.T) {
			body := "deps: {redis: {image: 'redis:7', port: 16379, env: {" + key + ": 'val'}}}"
			_, opts := setupDev(t, body)
			if _, err := Load(opts...); err == nil {
				t.Fatalf("accepted reserved env key %s", key)
			}
		})
	}
	secrets := []string{
		"POSTGRES_PASSWORD", "API_SECRET", "AUTH_TOKEN", "MY_API_KEY",
		"DATABASE_URL", "PG_DSN", "PRIVATE_KEY", "JWT_KEY", "CREDENTIAL",
	}
	for _, key := range secrets {
		t.Run("secret_"+key, func(t *testing.T) {
			body := "deps: {redis: {image: 'redis:7', port: 16379, env: {" + key + ": 'literal'}}}"
			_, opts := setupDev(t, body)
			if _, err := Load(opts...); err == nil {
				t.Fatalf("accepted literal secret %s", key)
			}
			fallback := "deps: {redis: {image: 'redis:7', port: 16379, env: {" + key + ": '${VAR:-default}'}}}"
			_, opts = setupDev(t, fallback)
			if _, err := Load(opts...); err == nil {
				t.Fatalf("accepted secret fallback %s", key)
			}
			ref := "deps: {redis: {image: 'redis:7', port: 16379, env: {" + key + ": '${VAR}'}}}"
			_, opts = setupDev(t, ref)
			if _, err := Load(opts...); err != nil {
				t.Fatalf("rejected valid secret ref %s: %v", key, err)
			}
		})
	}
}

func TestDotEnvValidation(t *testing.T) {
	valid := "# header comment\n\n  export FOO = \"bar=baz\"\nBAR='qux'\nPLAIN=hello\n"
	got, err := parseDotEnv([]byte(valid))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got["FOO"] != "bar=baz" || got["BAR"] != "qux" || got["PLAIN"] != "hello" {
		t.Fatalf("unexpected values: %+v", got)
	}
	for name, raw := range map[string]string{
		"missing_eq":       "NOT_AN_ASSIGNMENT\n",
		"mismatched_quote": "KEY=\"value'\n",
		"reserved_key":     "GOPATH=/evil\n",
		"invalid_key":      "123BAD=x\n",
		"cr_char":          "KEY=val\r\n",
		"nul_char":         "KEY=val\x00\n",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseDotEnv([]byte(raw)); err == nil {
				t.Fatalf("accepted malformed .env %q", raw)
			}
		})
	}
}

func TestWriteComposeRefusesSymlinkAndWrapperLifecycle(t *testing.T) {
	outside := t.TempDir()
	target := filepath.Join(outside, "victim.yaml")
	writeFile(t, target, "keep", 0o600)
	dir, opts := setupDev(t, "dashboard: {enabled: false}\ndeps: {redis: {image: 'redis:7.4-alpine', port: 16379}}")
	if err := os.Symlink(target, filepath.Join(dir, ComposeFile)); err != nil {
		t.Fatal(err)
	}
	r, err := Load(opts...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.WriteCompose(); err == nil {
		t.Fatal("WriteCompose accepted symlink target")
	}
	if readFile(target) != "keep" {
		t.Fatal("symlink target was modified")
	}
	if err := os.Remove(filepath.Join(dir, ComposeFile)); err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(dir, ".env"), "GGO_DEV_PG_PASSWORD=from-dotenv\nAPI_TOKEN=tok-1\n", 0o600)
	t.Setenv("GGO_DEV_PG_PASSWORD", "from-env")
	t.Setenv("API_TOKEN", "")
	if err := os.Unsetenv("API_TOKEN"); err != nil {
		t.Fatal(err)
	}
	r, err = New(t.Context(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	// Down/Status before compose.yaml exists are clean no-ops.
	if st, err := r.Status(t.Context()); err != nil || len(st.Containers) != 0 {
		t.Fatalf("empty status: %+v %v", st, err)
	}
	if err := r.Down(t.Context()); err != nil {
		t.Fatalf("empty down: %v", err)
	}
	if err := r.Up(t.Context()); err != nil {
		t.Fatal(err)
	}
	if envs := readFile(filepath.Join(dir, "envs")); !strings.Contains(envs, "PG=from-env") ||
		!strings.Contains(envs, "TOK=tok-1") {
		t.Fatalf("env precedence failed: %s", envs)
	}
	// Both JSON array and NDJSON ps output parse cleanly.
	writeFile(t, filepath.Join(dir, "ps_out"), "{\"Service\":\"redis\",\"State\":\"running\"}\n", 0o600)
	st, err := r.Status(t.Context())
	if err != nil || st.Containers["redis"] != "running" {
		t.Fatalf("NDJSON status: %+v %v", st, err)
	}
	if err := r.Down(t.Context()); err != nil {
		t.Fatal(err)
	}
	calls := readFile(filepath.Join(dir, "calls"))
	for _, want := range []string{"compose -p test -f compose.yaml up -d", "compose -p test -f compose.yaml down"} {
		if !strings.Contains(calls, want) {
			t.Fatalf("missing call %q in:\n%s", want, calls)
		}
	}

	// Rootful podman and missing podman fail cleanly.
	t.Setenv("ROOTLESS", "false")
	if _, err := New(t.Context(), opts...); err == nil {
		t.Fatal("accepted rootful podman")
	}
	if _, err := New(t.Context(), WithConfigPath(filepath.Join(dir, "ggo.dev.yaml")), WithPodmanBin("no-such-podman-xyz")); !errors.Is(err, exec.ErrNotFound) {
		t.Fatalf("want ErrNotFound, got %v", err)
	}
}

func TestConfigRejectsInvalidAndReportsMultipleErrors(t *testing.T) {
	dir, opts := setupDev(t, `dashboard: {bind_host: "0.0.0.0"}
services:
 - name: invalid
   dir: ../other
   http_port: 9876
   admin_port: 9876
   depends_on: [postgres]
`)
	_, err := New(t.Context(), opts...)
	if err == nil || !strings.Contains(err.Error(), "loopback") ||
		!strings.Contains(err.Error(), "9876") ||
		!strings.Contains(err.Error(), "postgres") ||
		!strings.Contains(err.Error(), "../other") ||
		readFile(filepath.Join(dir, "calls")) != "" {
		t.Fatalf("invalid diagnostics: %v", err)
	}
	for _, bad := range []string{
		"dashboard: {image: dashboard:latest}",
		"bad_field: value",
		"deps: {unknown: {port: 1234}}",
		"services: [{name: svc, dir: ., http_port: 8080, admin_port: 9001, ready_url: 'http://example.test/'}]",
	} {
		_, o := setupDev(t, bad)
		if _, err := Load(o...); err == nil {
			t.Errorf("accepted invalid config: %s", bad)
		}
	}
}
