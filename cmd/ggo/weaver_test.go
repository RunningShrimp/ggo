package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestDocsOTelWeaver(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("GOWORK", "off")
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(name, []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.org/store\n\ngo 1.26.0\n")
	write("store.go", "package store\n")
	snapshot := `{"openapi":"3.1.0","paths":{"/v1/orders/{id}":{"get":{"security":[],"parameters":[{"name":"user_id","in":"query"}]}}}}`
	write("api.json", snapshot)
	args := []string{"docs", "--snapshot", "api.json", "--out", "my output", "--otel-weaver"}
	if rc := run(args); rc != 0 {
		t.Fatalf("export rc %d", rc)
	}
	read := func(file string, dst any) {
		t.Helper()
		b, err := os.ReadFile(filepath.Join("my output", "telemetry", file))
		if err != nil || yaml.Unmarshal(b, dst) != nil {
			t.Fatalf("%s: %v %q", file, err, b)
		}
	}
	var manifest struct {
		Schema string `yaml:"schema_url"`
		Format string `yaml:"file_format"`
	}
	read("manifest.yaml", &manifest)
	if manifest.Format != "definition_manifest/2.0" {
		t.Fatalf("invalid manifest format %q", manifest.Format)
	}
	var registry struct {
		Groups []struct {
			Type       string
			Attributes []struct {
				ID, Type, Brief string
				Examples        []any
			}
		}
	}
	read("registry.yaml", &registry)
	if manifest.Schema == "" || len(registry.Groups) != 1 || registry.Groups[0].Type != "attribute_group" {
		t.Fatal(manifest, registry)
	}
	attrs := map[string]string{}
	for _, a := range registry.Groups[0].Attributes {
		if a.Brief == "" || len(a.Examples) == 0 {
			t.Fatal(a)
		}
		if a.ID == "http.route" && a.Examples[0] != "/v1/orders/{id}" {
			t.Fatal("expected template", a)
		}
		attrs[a.ID] = a.Type
	}
	if len(attrs) != 10 || attrs["http.request.method"] != "string" || attrs["http.response.status_code"] != "int" || attrs["rpc.service"] != "string" || attrs["gen_ai.usage.output_tokens"] != "int" {
		t.Fatal(attrs)
	}
	for _, key := range []string{"user_id", "order_id", "trace_id", "email"} {
		write("api.json", strings.Replace(snapshot, `"security":[]`, `"security":[],"x-otel-attributes":["`+key+`"]`, 1))
		if rc := run(args); rc != 1 {
			t.Fatalf("accepted metric key %s rc=%d", key, rc)
		}
	}
	write("api.json", snapshot)
	for _, sub := range []string{"attribute", "metric"} {
		if err := os.MkdirAll("otel/"+sub, 0755); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.org/store\n\ngo 1.26.0\nrequire go.opentelemetry.io/otel v1.0.0\nreplace go.opentelemetry.io/otel => ./otel\n")
	write("otel/go.mod", "module go.opentelemetry.io/otel\n\ngo 1.26.0\n")
	write("otel/attribute/a.go", "package attribute\nfunc String(k,v string) string{return k+v}\n")
	write("otel/metric/m.go", "package metric\nfunc WithAttributes(a string){}\n")
	write("store.go", `package store
 import ("go.opentelemetry.io/otel/metric";"go.opentelemetry.io/otel/attribute")
 func observe(){metric.WithAttributes(attribute.String("order_id","42"))}
 `)
	if rc := run(args); rc != 1 {
		t.Fatalf("GGO014 accepted: %d", rc)
	}
	write("store.go", "package store\n")
	args = append(args, "--weaver-check")
	path := os.Getenv("PATH")
	t.Setenv("PATH", dir)
	if rc := run(args); rc != 3 {
		t.Fatalf("missing weaver rc=%d", rc)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+path)
	write("weaver", "#!/bin/sh\n[ \"$1 $2 $3\" = 'registry check -r' ] && [ -f \"$4/registry.yaml\" ] && [ $# -eq 4 ]\n")
	if rc := run(args); rc != 0 {
		t.Fatalf("weaver check rc %d", rc)
	}
	write("weaver", "#!/bin/sh\nexit 1\n")
	if rc := run(args); rc != 1 {
		t.Fatalf("ignored failed check %d", rc)
	}
}
