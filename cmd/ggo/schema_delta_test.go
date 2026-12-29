package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/RunningShrimp/ggo/cmd/ggo/internal/contract"
)

type schemaMap = map[string]any

func deltaSchemaSnapshot(s any, in string, defs schemaMap) schemaMap {
	content := schemaMap{"content": schemaMap{"application/json": schemaMap{"schema": s}}}
	op := schemaMap{"security": []string{}}
	switch in {
	case "request":
		op["requestBody"] = content
	case "parameter":
		op["parameters"] = []any{schemaMap{"name": "size", "in": "query", "schema": s}}
	default:
		op["responses"] = schemaMap{"200": content}
	}
	return schemaMap{"openapi": "3.1.0", "paths": schemaMap{"/products": schemaMap{"post": op}}, "$defs": defs}
}
func compareSchemas(t *testing.T, oldDoc, newDoc schemaMap, want ...string) []contract.DeltaFinding {
	t.Helper()
	out, err := contract.Diff(writeFixtureSnapshot(t, oldDoc), writeFixtureSnapshot(t, newDoc), "")
	if slices.Contains(want, "input_problem") {
		if !errors.Is(err, contract.ErrInputProblem) {
			t.Fatalf("expected refusal, got %v %+v", err, out)
		}
	} else if err != nil {
		t.Fatalf("unexpected error %v %+v", err, out)
	}
	kinds := make([]string, len(out))
	for i, f := range out {
		kinds[i] = f.Kind
	}
	slices.Sort(want)
	if !slices.Equal(kinds, want) {
		t.Fatalf("got %+v want %v", out, want)
	}
	return out
}

func TestDelta_RecursiveRefCycleGuard(t *testing.T) {
	ref := schemaMap{"$ref": "#/$defs/A~1B~0"}
	snap := func(next any) schemaMap {
		return deltaSchemaSnapshot(ref, "response", schemaMap{"A/B~": schemaMap{"type": "object", "properties": schemaMap{"next": next, "value": schemaMap{"type": "integer"}}}})
	}
	base := snap(ref)
	compareSchemas(t, base, base)
	replaced := snap(schemaMap{"$ref": "#/$defs/End"})
	replaced["$defs"].(schemaMap)["End"] = schemaMap{"type": "object", "properties": schemaMap{"next": ref}}
	out := compareSchemas(t, base, replaced, "response_field_removed")
	if !strings.Contains(out[0].Detail, "next.value") {
		t.Fatal(out)
	}
	deep := schemaMap{"type": "string"}
	for range 34 {
		deep = schemaMap{"type": "array", "items": deep}
	}
	doc := deltaSchemaSnapshot(deep, "request", nil)
	compareSchemas(t, doc, doc, "input_problem")
}

func TestDelta_ExternalRefRejected(t *testing.T) {
	for _, path := range []string{"https://example.invalid/remote.json", "file:///etc/hosts", "../schema.json", "#/paths/products", "#/$defs/unknown"} {
		t.Run(path, func(t *testing.T) {
			doc := deltaSchemaSnapshot(schemaMap{"allOf": []any{schemaMap{"$ref": path}}}, "response", nil)
			compareSchemas(t, doc, doc, "input_problem")
		})
	}
}

func TestDelta_RefFieldRemovalDetected(t *testing.T) {
	// Use the real generator in a disposable consumer, without a CLI runtime dependency.
	dir := t.TempDir()
	root := repoRoot(t)
	gomod := fmt.Sprintf("module example.com/probe\n\ngo 1.26.0\n\nrequire (\n github.com/RunningShrimp/ggo/core v1.0.0\n github.com/RunningShrimp/ggo/contrib/openapi v1.0.0\n)\nreplace github.com/RunningShrimp/ggo/core => %q\nreplace github.com/RunningShrimp/ggo/contrib/openapi => %q\nreplace github.com/RunningShrimp/ggo/testkit => %q\n", filepath.Join(root, "core"), filepath.Join(root, "contrib/openapi"), filepath.Join(root, "testkit"))
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(gomod), 0644); err != nil {
		t.Fatal(err)
	}
	const program = `package main

import (
	"context"
	"encoding/json"
	"os"

	"github.com/RunningShrimp/ggo/contrib/openapi"
	"github.com/RunningShrimp/ggo/core/httpx"
)

type Order struct { SKU string ` + "`" + `validate:"required"` + "`" + ` }
type OrderV2 struct { SKU string ` + "`" + `validate:"required"` + "`" + `; Count int ` + "`" + `validate:"required"` + "`" + ` }
type Node struct { Parent *Node; Status string }
type NodeV2 struct { Parent *NodeV2 }

func snapshot[I,O any]() json.RawMessage {
	s,err:=httpx.New()
	if err!=nil{panic(err)}
	httpx.Post(s,"/products",func(context.Context,I)(O,error){var o O;return o,nil},httpx.Public())
	h,err:=openapi.NewHandler(openapi.WithServer(s))
	if err!=nil{panic(err)}
	return h.SpecJSON()
}
func main(){
	if err:=json.NewEncoder(os.Stdout).Encode([]json.RawMessage{snapshot[Order,Node](),snapshot[OrderV2,NodeV2]()});err!=nil{panic(err)}
}`
	if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte(program), 0644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "go", "run", "-mod=mod", ".")
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GOWORK=off")
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("generate snapshots: %v\n%s", err, raw)
	}
	var docs []schemaMap
	if err = json.Unmarshal(raw, &docs); err != nil || len(docs) != 2 || !strings.Contains(string(raw), "#/components/schemas/Node") {
		t.Fatalf("unexpected output %v %s", err, raw)
	}
	compareSchemas(t, docs[0], docs[0])
	out := compareSchemas(t, docs[0], docs[1], "required_param_added", "response_field_removed")
	if !strings.Contains(out[0].Detail, "Count") || !strings.Contains(out[1].Detail, "Status") {
		t.Fatalf("wrong fields %+v", out)
	}
}

func TestDelta_AnyOfNullableFlip(t *testing.T) {
	typ := schemaMap{"type": "integer"}
	defs := schemaMap{"Number": typ}
	ref := schemaMap{"$ref": "#/$defs/Number"}
	for _, schema := range []schemaMap{
		{"type": []string{"integer", "null"}},
		{"oneOf": []any{schemaMap{"type": "null"}, ref}},
		{"anyOf": []any{ref, schemaMap{"type": "null"}}},
	} {
		for _, in := range []string{"request", "response"} {
			a, b := deltaSchemaSnapshot(typ, in, defs), deltaSchemaSnapshot(schema, in, defs)
			if in == "request" {
				a, b = b, a
			}
			compareSchemas(t, a, b, "schema_nullability_changed")
			compareSchemas(t, b, a)
		}
	}
}

func TestDelta_ConstraintTightening(t *testing.T) {
	for _, tc := range []struct {
		key          string
		loose, tight any
	}{
		{"minLength", 1, 2}, {"maxLength", 5, 4}, {"minimum", 0, 1}, {"maximum", 20, 10}, {"minItems", 1, 2}, {"maxItems", 4, 3}, {"additionalProperties", true, false}, {"pattern", nil, "^[A-Z]+$"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			for _, in := range []string{"request", "response", "parameter"} {
				a, b := schemaMap{}, schemaMap{tc.key: tc.tight}
				if tc.loose != nil {
					a[tc.key] = tc.loose
				}
				if in == "response" {
					a, b = b, a
				}
				compareSchemas(t, deltaSchemaSnapshot(a, in, nil), deltaSchemaSnapshot(b, in, nil), "schema_constraint_tightened")
				compareSchemas(t, deltaSchemaSnapshot(b, in, nil), deltaSchemaSnapshot(a, in, nil))
			}
		})
	}
}

func TestDelta_CompositionsAndMedia(t *testing.T) {
	a, b := schemaMap{"type": "integer"}, schemaMap{"type": "string"}
	with := func(s any) schemaMap { return deltaSchemaSnapshot(s, "response", nil) }
	req := func(s any) schemaMap { return deltaSchemaSnapshot(s, "request", nil) }
	compareSchemas(t, with(a), with(b), "schema_type_changed")
	compareSchemas(t, req(schemaMap{"enum": []int{1, 2}}), req(schemaMap{"enum": []int{2}}), "schema_enum_changed")
	compareSchemas(t, with(schemaMap{"enum": []int{2}}), with(schemaMap{"enum": []int{2, 3}}), "schema_enum_changed")
	for _, k := range []string{"oneOf", "anyOf"} {
		small := schemaMap{k: []any{a, b}}
		large := schemaMap{k: []any{b, a, schemaMap{"type": "boolean"}}}
		compareSchemas(t, with(small), with(schemaMap{k: []any{b, a}}))
		compareSchemas(t, with(small), with(large), "schema_composition_changed")
		compareSchemas(t, with(large), with(small), "schema_composition_changed")
		compareSchemas(t, req(small), req(large))
		compareSchemas(t, req(large), req(small), "schema_composition_changed")
	}
	prop := schemaMap{"properties": schemaMap{"id": a}}
	merged := schemaMap{"allOf": []any{prop, schemaMap{"required": []string{"id"}}}}
	compareSchemas(t, with(merged), with(prop), "schema_constraint_tightened")
	compareSchemas(t, req(prop), req(merged), "required_param_added")
	compareSchemas(t, req(schemaMap{"allOf": []any{schemaMap{"maximum": 10}, schemaMap{"maximum": 20}}}), req(schemaMap{"maximum": 10}))
	without := req(a)
	delete(without["paths"].(schemaMap)["/products"].(schemaMap)["post"].(schemaMap), "requestBody")
	compareSchemas(t, req(a), without, "content_type_removed")
}

func TestDelta_RequiredAndEnumEdgeCases(t *testing.T) {
	a := schemaMap{"enum": []any{1, "1", "ok"}}
	b := schemaMap{"enum": []any{1, "ok"}}
	req := func(s any) schemaMap { return deltaSchemaSnapshot(s, "request", nil) }
	compareSchemas(t, req(a), req(b), "schema_enum_changed")
	compareSchemas(t, req(a), req(schemaMap{"allOf": []any{a, b}}), "schema_enum_changed")
	compareSchemas(t, req(schemaMap{"maximum": int64(9007199254740993)}), req(schemaMap{"maximum": int64(9007199254740992)}), "schema_constraint_tightened")
	compareSchemas(t, deltaSchemaSnapshot(schemaMap{"required": []string{"id"}}, "response", nil), deltaSchemaSnapshot(schemaMap{}, "response", nil), "schema_constraint_tightened")
	// Property literally named "$ref" must not be misread as a JSON Reference keyword.
	propRef := deltaSchemaSnapshot(schemaMap{"type": "object", "properties": schemaMap{"$ref": schemaMap{"type": "string"}}}, "response", nil)
	compareSchemas(t, propRef, propRef)
}
