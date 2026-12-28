package dev

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0700); err != nil {
		t.Fatal(err)
	}
}
func read(path string) string { raw, _ := os.ReadFile(path); return string(raw) }
func setup(t *testing.T, body string) (string, []Option) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("FAKE_DIR", dir)
	t.Setenv("GOWORK", "off")
	t.Setenv("GGO_DEV_PG_PASSWORD", "")
	cfg := filepath.Join(dir, "ggo.dev.yaml")
	write(t, cfg, "version: 1\nproject: test\n"+body)
	fake := filepath.Join(dir, "podman")
	write(t, fake, `#!/bin/sh
set -eu
cd "$FAKE_DIR"
echo "$*" >> calls
case "$1" in
 info) echo "${ROOTLESS:-true}";;
 ps) if [ -s containers ];then cat containers; else echo '[]';fi;;
 run) echo "${POSTGRES_PASSWORD:-}" >> passwords; echo 0123456789abcdef;;
 exec) if [ -f wait ]; then rm wait; exit 1;fi;;
 stop|rm) ;;
 *) exit 127;;
esac
`)
	return dir, []Option{WithConfigPath(cfg), WithPodmanBin(fake), WithShutdownTimeout(180 * time.Millisecond)}
}
func mustRunner(t *testing.T, opts ...Option) *Runner {
	t.Helper()
	r, err := NewRunner(t.Context(), opts...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}
func addr(t *testing.T, network string) (net.Listener, int) {
	t.Helper()
	host := "127.0.0.1"
	if network == "tcp6" {
		host = "[::1]"
	}
	l, err := net.Listen(network, host+":0")
	if err != nil {
		t.Fatal(err)
	}
	return l, l.Addr().(*net.TCPAddr).Port
}
func port(t *testing.T) int {
	l, p := addr(t, "tcp4")
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return p
}
func TestDevCheckPortsDetectsIPv4StaleListener(t *testing.T) {
	v4, a := addr(t, "tcp4")
	defer v4.Close()
	v6, b := addr(t, "tcp6")
	defer v6.Close()
	dir, opts := setup(t, fmt.Sprintf("dashboard: {enabled: false}\nservices: [{name: svc, dir: ., http_port: %d, admin_port: %d}]", a, b))
	r := mustRunner(t, opts...)
	conflicts, err := r.CheckPorts(t.Context())
	if err != nil || len(conflicts) != 2 {
		t.Fatalf("%v %v", conflicts, err)
	}
	seen := map[string]int{}
	for _, c := range conflicts {
		seen[c.Network] = c.Port
	}
	if seen["tcp4"] != a || seen["tcp6"] != b {
		t.Fatal(seen)
	}
	if err := r.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "lsof") || strings.Contains(read(filepath.Join(dir, "calls")), "run ") {
		t.Fatalf("conflict not surfaced before mutation %v", err)
	}
}
func TestDevRejectsInvalidConfigAndRootfulPodman(t *testing.T) {
	for _, body := range []string{
		"dashboard: {bind_host: 0.0.0.0}", "dashboard: {image: dashboard:latest}",
		"bad_field: value", "deps: {unknown: {port: 1234}}",
		"services: [{name: svc, dir: .., http_port: 8080, admin_port: 9001}]",
		"services: [{name: svc, dir: ., http_port: 8080, admin_port: 8080}]",
		"services: [{name: svc, dir: ., http_port: 8080, admin_port: 9001, ready_url: 'http://example.test/'}]",
		"deps: {postgres: {image: 'db:17', port: 5432, env: {POSTGRES_PASSWORD: literal}}}",
	} {
		_, opts := setup(t, body)
		if _, err := NewRunner(t.Context(), opts...); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
	t.Setenv("ROOTLESS", "false")
	_, opts := setup(t, "")
	if _, err := NewRunner(t.Context(), opts...); err == nil {
		t.Fatal("rootful podman accepted")
	}
}
func await(t *testing.T, done chan error, fn func() bool) {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for !fn() {
		select {
		case err := <-done:
			t.Fatalf("stopped before ready: %v", err)
		case <-time.After(30 * time.Millisecond):
		case <-deadline:
			t.Fatal("timeout")
		}
	}
}
func start(t *testing.T, r *Runner) (chan error, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Second)
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- r.Run(ctx) }()
	return done, cancel
}
func finish(t *testing.T, done chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("runner did not stop")
	}
}
func TestDevRunnerKillsProcessGroupOnCancel(t *testing.T) {
	dir, opts := setup(t, fmt.Sprintf(`dashboard: {enabled: false}
services:
 - name: worker
   dir: .
   http_port: %d
   admin_port: %d
   args: ["--demo"]
   env: {SECRET_TOKEN: "${TOKEN}"}
   watch: ["trigger"]
`, port(t), port(t)))
	write(t, dir+"/.env", "TOKEN=secret-not-for-logs\n")
	write(t, dir+"/trigger", "a")
	write(t, dir+"/go.mod", "module worker.test/app\n\ngo 1.26.0\n")
	write(t, dir+"/main.go", `package main
import("fmt";"os";"os/exec";"os/signal";"strconv";"syscall";"time";"strings")
func main(){
 if len(os.Args)<2||os.Args[1]!="--demo"||os.Getenv("OTEL_SERVICE_NAME")!="worker"||os.Getenv("GGO_DEV_HTTP_ADDR")==""||os.Getenv("GGO_DEV_ADMIN_ADDR")==""||os.Getenv("GGO_DEV_TRACE_INSPECT")!="1"{panic("bad environment")}
 signal.Ignore(syscall.SIGTERM)
 child:=exec.Command("sleep","60")
 if err:=child.Start();err!=nil{panic(err)}
 fmt.Println("token:",os.Getenv("SECRET_TOKEN"))
 fmt.Println(strings.Repeat("x",50000))
 os.WriteFile("child",[]byte(strconv.Itoa(child.Process.Pid)),0600)
 for {time.Sleep(time.Second)}
}`)
	var log bytes.Buffer
	r := mustRunner(t, append(opts, WithOutput(&log, &log))...)
	done, cancel := start(t, r)
	readPID := func() int { pid, _ := strconv.Atoi(read(dir + "/child")); return pid }
	await(t, done, func() bool { return readPID() > 0 })
	firstChild := readPID()
	other := mustRunner(t, opts...)
	status, err := other.Status(t.Context())
	if err != nil || status.Services["worker"] <= 0 {
		t.Fatalf("status=%+v err=%v", status, err)
	}
	write(t, dir+"/trigger", "file changed")
	await(t, done, func() bool { return readPID() > 0 && readPID() != firstChild })
	secondChild := readPID()
	cancel()
	finish(t, done)
	for _, pid := range []int{firstChild, secondChild, status.Services["worker"]} {
		await(t, nil, func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) })
	}
	if got := log.String(); !strings.Contains(got, "[worker] token:") || strings.Contains(got, "secret-not-for-logs") || len(got) > 25000 {
		t.Fatalf("log len %d preview %q", len(got), got[:min(110, len(got))])
	}
}

func TestDevPodmanReuseOwnershipHealthAndDown(t *testing.T) {
	p := port(t)
	dir, opts := setup(t, fmt.Sprintf(`dashboard: {enabled: false}
deps:
 postgres:
   image: docker.io/library/postgres:17-alpine
   port: %d
   healthcheck: ["pg_isready","-U","ggo"]
`, p))
	write(t, dir+"/wait", "1")
	calls := func() string { return read(dir + "/calls") }
	r := mustRunner(t, opts...)
	done, cancel := start(t, r)
	await(t, done, func() bool { return strings.Count(calls(), "exec ") >= 2 })
	cancel()
	finish(t, done)
	password := strings.TrimSpace(read(dir + "/passwords"))
	_, suffix, found := strings.Cut(calls(), "io.ggo.dev.spec_hash=")
	if !found || len(password) < 16 || strings.Contains(calls(), password) || !strings.Contains(calls(), fmt.Sprintf("127.0.0.1:%d:5432", p)) {
		t.Fatalf("unsafe run: %s", calls())
	}
	hash := strings.Fields(suffix)[0]
	if len(hash) != 16 {
		t.Fatal(hash)
	}
	seed := func(project, hash string) {
		write(t, dir+"/containers", fmt.Sprintf(`[{"Id":"0123456789abcdef","Names":[%q],"State":"running","Labels":{"io.ggo.dev.project":%q,"io.ggo.dev.dir_hash":%q,"io.ggo.dev.service":"postgres","io.ggo.dev.spec_hash":%q},"Ports":[{"host_port":%d}]}]`, r.deps["postgres"].name, project, r.dirHash, hash, p))
	}
	seed("test", hash)
	other := mustRunner(t, opts...)
	done, _ = start(t, other)
	await(t, done, func() bool { return strings.Count(calls(), "exec ") >= 3 })
	if strings.Count(calls(), "run ") != 1 || strings.Contains(calls(), "rm ") {
		t.Fatal(calls())
	}
	if err := r.Down(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	finish(t, done)
	seed("test", "different")
	done, cancel = start(t, r)
	await(t, done, func() bool { return strings.Count(calls(), "exec ") >= 4 })
	cancel()
	finish(t, done)
	if strings.Count(calls(), "run ") != 2 || strings.Count(calls(), "rm ") != 1 || !strings.Contains(calls(), "stop ") {
		t.Fatal(calls())
	}
	if err := r.Down(t.Context(), true); err != nil || strings.Count(calls(), "rm ") != 2 {
		t.Fatalf("down %v %s", err, calls())
	}
	seed("other", hash)
	if err := r.Run(t.Context()); err == nil {
		t.Fatal("accepted foreign container")
	}
	_ = r.Down(t.Context(), true)
	if strings.Count(calls(), "rm ") != 2 || strings.Count(calls(), "stop ") != 2 {
		t.Fatalf("modified unowned container: %s", calls())
	}
}

func TestDevSecureStateAndDependencySettings(t *testing.T) {
	dir, opts := setup(t, `deps:
 postgres: {image: "docker.io/library/postgres:17-alpine", port: 15432}
 redis: {image: "docker.io/library/redis:7.4-alpine", port: 16379}
 nats: {image: "docker.io/library/nats:2.11-alpine", port: 14222}
 nacos: {image: "docker.io/nacos/nacos-server:v2.4.3", port: 18848}
`)
	t.Setenv("TMPDIR", dir)
	t.Setenv("TMP", dir)
	write(t, dir+"/.env", "GGO_DEV_PG_PASSWORD=test:word@path\n")
	r := mustRunner(t, opts...)
	for key, want := range map[string]string{
		"OTEL_EXPORTER_OTLP_ENDPOINT": "http://127.0.0.1:4318",
		"REDIS_ADDR":                  "127.0.0.1:16379",
		"NACOS_ADDR":                  "127.0.0.1:18848",
	} {
		if r.env[key] != want {
			t.Errorf("incorrect %s", key)
		}
	}
	if r.env["DATABASE_URL"] != "" || r.env["NATS_URL"] != "" {
		t.Fatalf("DATABASE_URL/NATS_URL leaked into global env: %v", r.env)
	}
	if got := r.serviceEnv(ServiceSpec{DependsOn: []string{"postgres", "nats"}}); !slices.Contains(got, "DATABASE_URL=postgres://ggo:test%3Aword%40path@127.0.0.1:15432/ggo_dev?sslmode=disable") || !slices.Contains(got, "NATS_URL=nats://127.0.0.1:14222") {
		t.Fatalf("scoped dep env missing: %v", got)
	}
	if got := r.serviceEnv(ServiceSpec{}); slices.ContainsFunc(got, func(s string) bool { return strings.HasPrefix(s, "DATABASE_URL=") || strings.HasPrefix(s, "NATS_URL=") }) {
		t.Fatalf("undeclared deps leaked into service env: %v", got)
	}
	d := r.deps["dashboard"]
	if d.Image != "mcr.microsoft.com/dotnet/aspire-dashboard:9.5" || d.ports[4317] != 18889 || d.ports[4318] != 18890 || d.ports[18888] != 18888 {
		t.Fatalf("dashboard config %+v", d)
	}
	if err := os.Symlink(dir+"/.env", filepath.Join(dir, r.key+".state")); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Status(t.Context()); err == nil {
		t.Fatal("accepted unsafe control file")
	}
}
func TestDevRejectsCredentialExpansionAndReservedEnv(t *testing.T) {
	for _, s := range []string{
		"deps: {postgres: {port: 15432, image: 'pg:17', env: {POSTGRES_PASSWORD: '$MISSING-inline-secret'}}}",
		"deps: {postgres: {port: 15432, image: 'pg:17', env: {POSTGRES_PASSWORD: '${PG_PW:-devonly}'}}}",
		"deps: {postgres: {port: 15432, image: 'pg:17', env: {CONTAINER_HOST: 'ssh://remote/podman'}}}",
		"deps: {postgres: {port: 15432, image: 'pg:17', env: {LD_PRELOAD: '/tmp/lib.so'}}}",
		"deps: {postgres: {port: 15432, image: 'pg:17', env: {HTTP_PROXY: 'http://evil'}}}",
		"deps: {postgres: {port: 15432, image: 'pg:17', env: {https_proxy: 'http://evil'}}}",
		"deps: {postgres: {port: 15432, image: 'pg:17', env: {ALL_PROXY: 'http://evil'}}}",
		"deps: {postgres: {port: 15432, image: 'pg:17', env: {REGISTRY_AUTH_FILE: '/tmp/a'}}}",
		"deps: {postgres: {port: 15432, image: 'pg:17', env: {DOCKER_CONFIG: '/tmp/d'}}}",
		"deps: {postgres: {port: 15432, image: 'pg:17', env: {SSL_CERT_FILE: '/tmp/c'}}}",
		"deps: {postgres: {port: 15432, image: 'pg:17', env: {GOCACHE: '/tmp/g'}}}",
		"deps: {postgres: {port: 15432, image: 'pg:17', env: {GOFLAGS: '-mod=mod'}}}",
	} {
		_, opts := setup(t, s)
		if _, err := NewRunner(t.Context(), opts...); err == nil {
			t.Errorf("accepted unsafe env %s", s)
		}
	}
	digest := "docker.io/library/redis@sha256:" + strings.Repeat("a", 64)
	_, opts := setup(t, "dashboard: {enabled: false, bind_host: '0.0.0.0'}\ndeps: {redis: {port: 16379, image: '"+digest+"'}}")
	if _, err := NewRunner(t.Context(), opts...); err != nil {
		t.Fatalf("rejected digest image or disabled dashboard bind_host: %v", err)
	}
}

func TestDevConfigReportsMultipleErrorsBeforePodman(t *testing.T) {
	dir, opts := setup(t, `dashboard: {bind_host: "0.0.0.0"}
services:
 - name: invalid
   dir: ../other
   http_port: 9876
   admin_port: 9876
   depends_on: [postgres]
`)
	_, err := NewRunner(t.Context(), opts...)
	if err == nil || !strings.Contains(err.Error(), "loopback") || !strings.Contains(err.Error(), "9876") || !strings.Contains(err.Error(), "postgres") || !strings.Contains(err.Error(), "../other") || read(dir+"/calls") != "" {
		t.Fatalf("invalid diagnostics %v", err)
	}
}

func TestDevCheckPortsPodmanContiguousMapping(t *testing.T) {
	listener, p := addr(t, "tcp4")
	defer listener.Close()
	dir, opts := setup(t, fmt.Sprintf("dashboard: {enabled: true, otlp_http_port: %d}", p))
	r := mustRunner(t, opts...)
	for _, tc := range []struct {
		start, width int
		ip, protocol string
		want         int
	}{
		{p - 1, 2, "127.0.0.1", "tcp", 0},
		{p - 1, 1, "127.0.0.1", "tcp", 1},
		{p, 1, "127.0.0.1", "udp", 1},
		{p, 1, "127.0.0.2", "tcp", 1},
	} {
		write(t, dir+"/containers", fmt.Sprintf(`[{"Id":"0123456789abcdef","Names":[%q],"State":"running","Labels":{"io.ggo.dev.project":"test","io.ggo.dev.dir_hash":%q,"io.ggo.dev.service":"dashboard"},"Ports":[{"host_ip":%q,"host_port":%d,"range":%d,"protocol":%q}]}]`, r.deps["dashboard"].name, r.dirHash, tc.ip, tc.start, tc.width, tc.protocol))
		got, err := r.CheckPorts(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		count := 0
		for _, conflict := range got {
			if conflict.Port == p && conflict.Network == "tcp4" {
				count++
			}
		}
		if count != tc.want {
			t.Errorf("mapping %+v: got %v", tc, got)
		}
	}
}

func TestDevStatusReadOnlyAndLinesFlush(t *testing.T) {
	dir, opts := setup(t, "dashboard: {enabled: false}")
	t.Setenv("TMPDIR", dir)
	t.Setenv("TMP", dir)
	var log bytes.Buffer
	r := mustRunner(t, append(opts, WithOutput(&log, &log))...)
	st, err := r.Status(t.Context())
	if err != nil || len(st.Services) != 0 {
		t.Fatalf("status=%+v err=%v", st, err)
	}
	if _, err := os.Stat(filepath.Join(dir, r.key+".state")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Status created state file: %v", err)
	}
	w := &lines{r: r, name: "svc", out: &log}
	if _, err := w.Write([]byte("partial-without-newline")); err != nil {
		t.Fatal(err)
	}
	w.Flush()
	if !strings.Contains(log.String(), "[svc] partial-without-newline\n") {
		t.Fatalf("partial line not flushed: %q", log.String())
	}
}
