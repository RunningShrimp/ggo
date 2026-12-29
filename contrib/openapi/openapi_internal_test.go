package openapi

import (
	"reflect"
	"slices"
	"testing"
)

func TestBuildStructObjectPreDiveRequiredSemantics(t *testing.T) {
	type sample struct {
		Optional string   `json:"optional"`
		Tags     []string `json:"tags" validate:"dive,required"`
		Must     string   `json:"must,omitempty" validate:" omitempty , required "`
		Bounded  int      `json:"bounded" validate:"min=1,max=10"`
	}
	sb := newSchemaBuilder()
	obj := sb.buildStructObject(reflect.TypeFor[sample](), false)
	req, _ := obj["required"].([]string)
	if slices.Contains(req, "optional") || slices.Contains(req, "tags") || slices.Contains(req, "bounded") {
		t.Fatalf("unexpected optional fields marked required: %+v", req)
	}
	if !slices.Contains(req, "must") {
		t.Fatalf("expected trimmed pre-dive required field in required list: %+v", req)
	}
	props := obj["properties"].(map[string]any)
	bounded := props["bounded"].(map[string]any)
	if bounded["minimum"] != float64(1) || bounded["maximum"] != float64(10) {
		t.Fatalf("expected min/max mapped to minimum/maximum, got %+v", bounded)
	}
}
