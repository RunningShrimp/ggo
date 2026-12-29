package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func runDelta(t *testing.T, kind, before, after string, want int) string {
	t.Helper()
	var code int
	got := captureStdout(t, func() {
		code = run([]string{"delta", "--kind=" + kind, "--old=" + before, "--new=" + after, "--format=json"})
	})
	if code != want {
		t.Fatalf("%s exit %d want %d: %s", kind, code, want, got)
	}
	return got
}
func TestDelta_BufMissingExits3(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	out := runDelta(t, "proto", "a.proto", "b.proto", 3)
	if !json.Valid([]byte(out)) || !strings.Contains(out, "buf") {
		t.Fatal(out)
	}
}
func TestDelta_BufLocalArgumentsAndDiagnostics(t *testing.T) {
	dir := t.TempDir()
	a, b := writeDeltaSnap(t, dir, "old.proto", "syntax = \"proto3\";"), writeDeltaSnap(t, dir, "new.proto", "syntax = \"proto3\";")
	args := filepath.Join(dir, "args")
	t.Setenv("ARGS", args)
	t.Setenv("PATH", dir)
	const script = `#!/bin/sh
printf '%s\n' "$@" > "$ARGS"
printf '%s\n' '{"path":"a.proto","type":"FIELD_NO_DELETE","message":"field removed"}' '{"path":"b.proto","type":"RPC_NO_DELETE","message":"rpc removed"}' >&2
exit 100
`
	if err := os.WriteFile(filepath.Join(dir, "buf"), []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"--config", "https://example.invalid/old.git", "../old.proto", a + "#branch=master"} {
		runDelta(t, "proto", bad, b, 2)
		runDelta(t, "proto", a, bad, 2)
	}
	if _, err := os.Stat(args); err == nil {
		t.Fatal("invalid input invoked buf")
	}
	out := runDelta(t, "proto", a, b, 1)
	if got := readAdapterFile(t, dir, "args"); got != "breaking\n--against\n"+a+"\n--error-format\njson\n--\n"+b+"\n" {
		t.Fatal(got)
	}
	if !json.Valid([]byte(out)) || strings.Count(out, "proto_") != 2 || !strings.Contains(out, "rpc removed") || !strings.Contains(out, "a.proto") {
		t.Fatal(out)
	}
	if err := os.WriteFile(filepath.Join(dir, "buf"), []byte("#!/bin/sh\nexit 0\n"), 0755); err != nil {
		t.Fatal(err)
	}
	runDelta(t, "proto", a, b, 0)
}
func TestDelta_AsyncAPIBreaking(t *testing.T) {
	snapshot := func(payload, headers schemaMap) schemaMap {
		message := schemaMap{"payload": payload, "headers": headers}
		return schemaMap{"asyncapi": "3.0.0", "channels": schemaMap{"orders": schemaMap{"messages": schemaMap{"created": schemaMap{"$ref": "#/components/messages/Event"}}}}, "components": schemaMap{"messages": schemaMap{"Event": message}, "schemas": schemaMap{"Order": schemaMap{"type": "object", "properties": schemaMap{"sku": schemaMap{"type": "string"}}}}}}
	}
	header := schemaMap{"properties": schemaMap{"idempotency_key": schemaMap{"type": "string"}}}
	old := snapshot(schemaMap{"$ref": "#/components/schemas/Order"}, header)
	base := writeFixtureSnapshot(t, old)
	runDelta(t, "asyncapi", base, base, 0)
	changed := snapshot(schemaMap{"type": "object", "required": []string{"id"}}, schemaMap{})
	out := runDelta(t, "asyncapi", base, writeFixtureSnapshot(t, changed), 1)
	for _, want := range []string{"orders", "created", "payload", "headers", "sku", "idempotency_key", "response_field_removed", "required_param_added"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s: %s", want, out)
		}
	}
	for _, channels := range []schemaMap{{}, {"orders": schemaMap{"messages": schemaMap{}}}, {"orders": schemaMap{"messages": schemaMap{"created": schemaMap{}}}}} {
		changed["channels"] = channels
		if out = runDelta(t, "asyncapi", base, writeFixtureSnapshot(t, changed), 1); !strings.Contains(out, "removed") {
			t.Fatal(out)
		}
	}
	changed["asyncapi"] = "2.6.0"
	runDelta(t, "asyncapi", base, writeFixtureSnapshot(t, changed), 2)
	// AsyncAPI message $ref with JSON Pointer escaping (~1, ~0).
	escOld := schemaMap{"asyncapi": "3.0.0", "channels": schemaMap{"orders": schemaMap{"messages": schemaMap{"created": schemaMap{"$ref": "#/components/messages/A~1B~0"}}}}, "components": schemaMap{"messages": schemaMap{"A/B~": schemaMap{"payload": schemaMap{"type": "object"}}}}}
	escPath := writeFixtureSnapshot(t, escOld)
	runDelta(t, "asyncapi", escPath, escPath, 0)
	badRef := schemaMap{"asyncapi": "3.0.0", "channels": schemaMap{"orders": schemaMap{"messages": schemaMap{"created": schemaMap{"$ref": "#/components/messages/missing"}}}}}
	badOut := runDelta(t, "asyncapi", escPath, writeFixtureSnapshot(t, badRef), 1)
	if !strings.Contains(badOut, "input_problem") || !strings.Contains(badOut, `"count": 1`) {
		t.Fatalf("expected input_problem finding in AsyncAPI error JSON, got: %s", badOut)
	}

	// AsyncAPI channel $ref dereferencing (with JSON Pointer escaping).
	chanOld := schemaMap{
		"asyncapi": "3.0.0",
		"channels": schemaMap{"orders": schemaMap{"$ref": "#/components/channels/Orders~1V1"}},
		"components": schemaMap{
			"channels": schemaMap{
				"Orders/V1": schemaMap{
					"messages": schemaMap{"created": schemaMap{"payload": schemaMap{"type": "object", "properties": schemaMap{"id": schemaMap{"type": "string"}}}}},
				},
			},
		},
	}
	chanNew := schemaMap{
		"asyncapi": "3.0.0",
		"channels": schemaMap{"orders": schemaMap{"$ref": "#/components/channels/Orders~1V1"}},
		"components": schemaMap{
			"channels": schemaMap{
				"Orders/V1": schemaMap{
					"messages": schemaMap{"created": schemaMap{"payload": schemaMap{"type": "object"}}},
				},
			},
		},
	}
	chanOldP := writeFixtureSnapshot(t, chanOld)
	chanNewP := writeFixtureSnapshot(t, chanNew)
	runDelta(t, "asyncapi", chanOldP, chanOldP, 0)
	chanOut := runDelta(t, "asyncapi", chanOldP, chanNewP, 1)
	if !strings.Contains(chanOut, "response_field_removed") || !strings.Contains(chanOut, "id") {
		t.Fatalf("expected channel $ref field removal detected, got: %s", chanOut)
	}

	// Text mode must print error details on ErrInputProblem, never "no contract differences".
	oldStderr := os.Stderr
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = pw
	var stderrBuf bytes.Buffer
	done := make(chan struct{})
	go func() {
		_, _ = stderrBuf.ReadFrom(pr)
		close(done)
	}()
	var textRC int
	textOut := captureStdout(t, func() {
		textRC = run([]string{"delta", "--kind=asyncapi", "--old=" + escPath, "--new=" + writeFixtureSnapshot(t, badRef), "--format=text"})
	})
	_ = pw.Close()
	os.Stderr = oldStderr
	<-done
	if textRC != 1 || strings.Contains(textOut, "no contract differences") ||
		!strings.Contains(textOut, "input_problem") || !strings.Contains(stderrBuf.String(), "ggo delta:") {
		t.Fatalf("bad text mode error output: rc=%d stdout=%q stderr=%q", textRC, textOut, stderrBuf.String())
	}
}
func exportDocs(t *testing.T, doc schemaMap) string {
	t.Helper()
	out := t.TempDir()
	if rc := run([]string{"docs", "--snapshot=" + writeFixtureSnapshot(t, doc), "--out=" + out}); rc != 0 {
		t.Fatalf("docs rc=%d", rc)
	}
	return out
}
func TestDocs_100RoutesIndexUnder4KB(t *testing.T) {
	paths := schemaMap{}
	doc := schemaMap{"openapi": "3.1.0", "paths": paths}
	for i := range 100 {
		paths[fmt.Sprintf("/api/v1/orders/long-product-name-%d", i)] = schemaMap{"get": schemaMap{"security": []string{}, "parameters": []any{schemaMap{"name": "quantity", "in": "query", "required": true}}, "responses": schemaMap{"422": schemaMap{"x-error-codes": []string{"BAD_QUANTITY"}}}}}
	}
	out := exportDocs(t, doc)
	index := readAdapterFile(t, out, "llms.txt")
	if len(index) >= 4096 || !strings.Contains(index, "[orders](llms/orders.txt)") || !strings.Contains(index, "100 endpoints") {
		t.Fatal(index)
	}
	module := readAdapterFile(t, out, "llms/orders.txt")
	full := readAdapterFile(t, out, "llms-full.txt")
	for _, s := range []string{module, full} {
		for _, want := range []string{"BAD_QUANTITY", "422", "public", "quantity", "query", "long-product-name-99"} {
			if !strings.Contains(s, want) {
				t.Fatalf("missing %s", want)
			}
		}
	}
	machine := readAdapterFile(t, out, "llms/_index.json")
	if !json.Valid([]byte(machine)) || !strings.Contains(machine, fmt.Sprintf("%x", sha256.Sum256([]byte(module)))) || !strings.Contains(machine, "orders") || !strings.Contains(machine, "100") {
		t.Fatal(machine)
	}
	for i := range 200 {
		paths[fmt.Sprintf("/v1/module%d", i)] = schemaMap{"get": schemaMap{"security": []string{}}}
	}
	doc["info"] = schemaMap{"title": strings.Repeat("界", 4096)}
	out = exportDocs(t, doc)
	if index = readAdapterFile(t, out, "llms.txt"); len(index) >= 4096 || !strings.Contains(index, "more modules in llms/_index.json") {
		t.Fatal(index)
	}
	if !strings.Contains(readAdapterFile(t, out, "llms/_index.json"), "module199") {
		t.Fatal("truncated machine index")
	}
}
func TestDocs_SanitizesMaliciousTag(t *testing.T) {
	doc := orderSnapshot("")
	doc["paths"].(schemaMap)["/v1/users"].(schemaMap)["get"].(schemaMap)["tags"] = []string{"../../etc/SECRETS", "ignored"}
	out := exportDocs(t, doc)
	entries, err := os.ReadDir(filepath.Join(out, "llms"))
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile("^[a-z0-9_-]+[.]txt$")
	for _, f := range entries {
		if f.Name() != "_index.json" && !re.MatchString(f.Name()) {
			t.Errorf("unsafe module %q", f.Name())
		}
	}
	if strings.Contains(readAdapterFile(t, out, "llms.txt"), "../") {
		t.Fatal("unsafe index link")
	}
	outside := t.TempDir()
	bad := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(bad, "llms")); err != nil {
		t.Fatal(err)
	}
	if rc := run([]string{"docs", "--snapshot=" + writeFixtureSnapshot(t, doc), "--out=" + bad}); rc == 0 {
		t.Fatal("accepted escaped output")
	}
	if ents, err := os.ReadDir(outside); err != nil || len(ents) != 0 {
		t.Fatal("escaped root", err, ents)
	}
}
func TestDocs_DeterministicOutput(t *testing.T) {
	doc := orderSnapshot("")
	doc["paths"].(schemaMap)["/v1/users"].(schemaMap)["get"].(schemaMap)["tags"] = []string{"People"}
	read := func(dir string) map[string]string {
		files := map[string]string{}
		err := filepath.WalkDir(dir, func(path string, f os.DirEntry, err error) error {
			if err == nil && !f.IsDir() {
				rel, _ := filepath.Rel(dir, path)
				files[rel] = readAdapterFile(t, dir, rel)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return files
	}
	a, b := read(exportDocs(t, doc)), read(exportDocs(t, doc))
	if !reflect.DeepEqual(a, b) || !strings.Contains(a["llms/people.txt"], "users:list") || a["llms/_index.json"] == "" {
		t.Fatal("missing tag, auth or unstable output")
	}
	raw := `{"paths":{},"openapi":"3.1.0","info":{"version":"a","title":"b"}}`
	out := t.TempDir()
	if rc := run([]string{"docs", "--snapshot=" + writeDeltaSnap(t, t.TempDir(), "raw.json", raw), "--out=" + out}); rc != 0 {
		t.Fatal(rc)
	}
	if !strings.HasPrefix(strings.TrimSpace(readAdapterFile(t, out, "openapi.json")), "{\n  \"info\"") {
		t.Fatal("OpenAPI keys are not sorted")
	}
	// Stale llms/*.txt removed, newlines sanitized, colliding tags disambiguated.
	if err := os.WriteFile(filepath.Join(out, "llms", "stale.txt"), []byte("old"), 0644); err != nil {
		t.Fatal(err)
	}
	collide := schemaMap{
		"openapi": "3.1.0",
		"info":    schemaMap{"title": "Line1\nLine2", "version": "1.0\r\n2"},
		"paths": schemaMap{
			"/a": schemaMap{"get": schemaMap{"tags": []string{"a/b"}, "security": []string{}}},
			"/b": schemaMap{"get": schemaMap{"tags": []string{"a_b"}, "security": []string{}}},
		},
	}
	if rc := run([]string{"docs", "--snapshot=" + writeFixtureSnapshot(t, collide), "--out=" + out}); rc != 0 {
		t.Fatal(rc)
	}
	if _, err := os.Stat(filepath.Join(out, "llms", "stale.txt")); !os.IsNotExist(err) {
		t.Fatal("stale llms file not removed")
	}
	idx := readAdapterFile(t, out, "llms.txt")
	if !strings.Contains(idx, "# Line1 Line2") || !strings.Contains(idx, "API version 1.0  2") {
		t.Fatalf("newlines not sanitized in llms.txt: %q", idx)
	}
	entries, err := os.ReadDir(filepath.Join(out, "llms"))
	if err != nil {
		t.Fatal(err)
	}
	txtCount := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".txt") {
			txtCount++
		}
	}
	if txtCount != 2 {
		t.Fatalf("colliding tags merged: %v", entries)
	}
}
