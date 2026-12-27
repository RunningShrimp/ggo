package yaml_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	yamlcfg "github.com/RunningShrimp/ggo/contrib/config/yaml"
	"github.com/RunningShrimp/ggo/core/spi"
)

type sampleService struct {
	Host     string            `json:"host"`
	Port     int               `json:"port"`
	Notes    string            `json:"notes"`
	Tags     []string          `json:"tags"`
	Targets  []sampleTarget    `json:"targets"`
	Inline   map[string]any    `json:"inline"`
	Escaped  string            `json:"escaped"`
	Defaults map[string]string `json:"defaults"`
}

type sampleTarget struct {
	Name   string `json:"name"`
	Weight int    `json:"weight"`
}

func TestDecodeToJSON_RichYAMLFeatures(t *testing.T) {
	input := `
defaults: &defs
  env: prod
  region: ap-east-1
host: api.example.com
port: 8443
notes: |
  line one
  line two
tags:
  - alpha
  - beta
targets:
  - name: primary
    weight: 80
  - name: canary
    weight: 20
inline: {mode: fast, retries: 3}
escaped: "hello\n\"world\""
merged:
  <<: *defs
  region: us-west-2
`
	out, err := yamlcfg.DecodeToJSON([]byte(input))
	if err != nil {
		t.Fatalf("DecodeToJSON failed: %v", err)
	}
	var got sampleService
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("unmarshal normalized JSON: %v (raw=%s)", err, out)
	}
	if got.Host != "api.example.com" || got.Port != 8443 {
		t.Fatalf("host/port mismatch: %+v", got)
	}
	if got.Notes != "line one\nline two\n" {
		t.Fatalf("multiline scalar mismatch: %q", got.Notes)
	}
	if !reflect.DeepEqual(got.Tags, []string{"alpha", "beta"}) {
		t.Fatalf("tags mismatch: %v", got.Tags)
	}
	wantTargets := []sampleTarget{{Name: "primary", Weight: 80}, {Name: "canary", Weight: 20}}
	if !reflect.DeepEqual(got.Targets, wantTargets) {
		t.Fatalf("targets mismatch: %+v", got.Targets)
	}
	if got.Escaped != "hello\n\"world\"" {
		t.Fatalf("escaped mismatch: %q", got.Escaped)
	}
	if got.Inline["mode"] != "fast" || got.Inline["retries"] != float64(3) {
		t.Fatalf("flow syntax mismatch: %+v", got.Inline)
	}
	var raw map[string]any
	if err := json.Unmarshal(out, &raw); err != nil {
		t.Fatal(err)
	}
	merged, ok := raw["merged"].(map[string]any)
	if !ok || merged["env"] != "prod" || merged["region"] != "us-west-2" {
		t.Fatalf("anchor merge mismatch: %+v", raw["merged"])
	}
}

func TestDecodeToJSON_RejectsNonStringKeysAndMultiDoc(t *testing.T) {
	cases := []struct {
		name string
		in   string
	}{
		{"int key", "123: value\n"},
		{"bool key", "true: value\n"},
		{"null key", "null: value\n"},
		{"nested int key", "outer:\n  1: bad\n"},
		{"flow seq key", "[a, b]: bad\n"},
		{"duplicate key", "a: 1\na: 2\n"},
		{"multi doc", "a: 1\n---\nb: 2\n"},
		{"nan float", "x: .nan\n"},
		{"inf float", "x: .inf\n"},
		{"malformed yaml", "a: [unclosed\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if out, err := yamlcfg.DecodeToJSON([]byte(tc.in)); err == nil {
				t.Fatalf("expected error for %s, got JSON: %s", tc.name, out)
			}
		})
	}
}

func TestDecodeToJSON_EmptyAndCommentOnly(t *testing.T) {
	for _, in := range []string{"", "   \n# just a comment\n"} {
		out, err := yamlcfg.DecodeToJSON([]byte(in))
		if err != nil {
			t.Fatalf("unexpected error for %q: %v", in, err)
		}
		if string(out) != "{}" {
			t.Fatalf("got %s, want {}", out)
		}
	}
}

func TestNewFileSource_UsesRootAndBounds(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "app.yaml")
	if err := os.WriteFile(path, []byte("name: demo\nport: 9090\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := yamlcfg.NewFileSource(yamlcfg.WithRoot(dir), yamlcfg.WithFile("app.yaml"))
	if err != nil {
		t.Fatalf("NewFileSource: %v", err)
	}
	ev, err := src.Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if ev.Format != spi.FormatJSON {
		t.Fatalf("Format = %v, want FormatJSON", ev.Format)
	}
	if !strings.Contains(string(ev.Data), `"name":"demo"`) {
		t.Fatalf("unexpected data: %s", ev.Data)
	}
	ch, err := src.Watch(context.Background())
	if ch != nil || err != nil {
		t.Fatalf("static Watch = (%v, %v), want (nil, nil)", ch, err)
	}

	// Reject path traversal outside root.
	badSrc, err := yamlcfg.NewFileSource(yamlcfg.WithRoot(dir), yamlcfg.WithFile("../secret.yaml"))
	if err != nil {
		t.Fatalf("NewFileSource traversal: %v", err)
	}
	if _, err := badSrc.Load(context.Background()); err == nil {
		t.Fatal("expected error for traversal outside root")
	}

	// Reject oversized file.
	bigSrc, err := yamlcfg.NewFileSource(yamlcfg.WithRoot(dir), yamlcfg.WithFile("app.yaml"), yamlcfg.WithMaxBytes(4))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bigSrc.Load(context.Background()); err == nil {
		t.Fatal("expected error for oversized file")
	}

	// Reject nil option.
	if _, err := yamlcfg.NewFileSource(nil); err == nil {
		t.Fatal("expected error for nil option")
	}
}

type stubSource struct {
	load  spi.ConfigEvent
	watch chan spi.ConfigEvent
}

func (s *stubSource) Name() string                                  { return "stub" }
func (s *stubSource) Load(context.Context) (spi.ConfigEvent, error) { return s.load, nil }
func (s *stubSource) Watch(context.Context) (<-chan spi.ConfigEvent, error) {
	if s.watch == nil {
		return nil, nil
	}
	return s.watch, nil
}

func TestWrapSource_ConvertsYAMLAndPassesJSON(t *testing.T) {
	if _, err := yamlcfg.WrapSource(nil); err == nil {
		t.Fatal("expected error for nil source")
	}
	var typedNil *stubSource
	if _, err := yamlcfg.WrapSource(typedNil); err == nil {
		t.Fatal("expected error for typed-nil source")
	}

	watchCh := make(chan spi.ConfigEvent, 3)
	raw := &stubSource{
		load:  spi.ConfigEvent{Data: []byte("port: 8080\n"), Format: spi.FormatYAML, Version: "v1"},
		watch: watchCh,
	}
	wrapped, err := yamlcfg.WrapSource(raw)
	if err != nil {
		t.Fatal(err)
	}
	ev, err := wrapped.Load(context.Background())
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if ev.Format != spi.FormatJSON || ev.Version != "v1" || string(ev.Data) != `{"port":8080}` {
		t.Fatalf("unexpected load event: %+v data=%s", ev, ev.Data)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	outCh, err := wrapped.Watch(ctx)
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	watchCh <- spi.ConfigEvent{Data: []byte("port: 9000\n"), Format: spi.FormatYAML, Version: "v2"}
	watchCh <- spi.ConfigEvent{Data: []byte(`{"port":9001}`), Format: spi.FormatJSON, Version: "v3"}
	watchCh <- spi.ConfigEvent{Data: []byte("1: bad\n"), Format: spi.FormatYAML, Version: "v4"}

	select {
	case e := <-outCh:
		if e.Format != spi.FormatJSON || e.Version != "v2" || string(e.Data) != `{"port":9000}` {
			t.Fatalf("v2 mismatch: %+v %s", e, e.Data)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for v2")
	}
	select {
	case e := <-outCh:
		if e.Format != spi.FormatJSON || e.Version != "v3" || string(e.Data) != `{"port":9001}` {
			t.Fatalf("v3 mismatch: %+v %s", e, e.Data)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for v3")
	}
	select {
	case e := <-outCh:
		if e.Format != spi.FormatYAML || e.Version != "v4" {
			t.Fatalf("expected invalid YAML event to stay FormatYAML so caller rejects, got %+v", e)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for v4")
	}
}

func TestWithName(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "cfg.yaml"), []byte("a: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := yamlcfg.NewFileSource(yamlcfg.WithRoot(dir), yamlcfg.WithFile("cfg.yaml"), yamlcfg.WithName("custom-yaml"))
	if err != nil {
		t.Fatalf("NewFileSource: %v", err)
	}
	if src.Name() != "custom-yaml" {
		t.Fatalf("Name() = %q, want custom-yaml", src.Name())
	}
}

type panicSource struct{ stubSource }

func (panicSource) Watch(context.Context) (<-chan spi.ConfigEvent, error) { panic("watch") }

func TestWrapSourceWatchPanicIsReported(t *testing.T) {
	s, err := yamlcfg.WrapSource(&panicSource{})
	if err != nil {
		t.Fatal(err)
	}
	if out, err := s.Watch(t.Context()); out != nil || err == nil || !strings.Contains(err.Error(), "panic") {
		t.Fatalf("watch panic was not reported: %v %v", out, err)
	}
}

func TestWrapSourceCancelWhileForwarding(t *testing.T) {
	in := make(chan spi.ConfigEvent)
	s, err := yamlcfg.WrapSource(&stubSource{watch: in})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	out, err := s.Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	in <- spi.ConfigEvent{Format: spi.FormatJSON}
	cancel()
	for {
		select {
		case _, open := <-out:
			if !open {
				return
			}
		case <-time.After(time.Second):
			t.Fatal("canceled watcher did not exit")
		}
	}
}
