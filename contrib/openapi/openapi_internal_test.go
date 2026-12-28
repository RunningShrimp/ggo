package openapi

import (
	"reflect"
	"slices"
	"testing"
)

func TestBuildStructObjectExactRequiredToken(t *testing.T) {
	type sample struct {
		Reason string `json:"reason,omitempty" validate:"required_if=Flag true"`
		Must   string `json:"must,omitempty" validate:"omitempty,required"`
	}
	sb := newSchemaBuilder()
	obj := sb.buildStructObject(reflect.TypeFor[sample](), false)
	req, _ := obj["required"].([]string)
	if slices.Contains(req, "reason") || !slices.Contains(req, "must") {
		t.Fatalf("unexpected required fields: %+v", req)
	}
}
