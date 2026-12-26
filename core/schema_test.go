package core

import "testing"

func TestSchemaAnyField(t *testing.T) {
	type response struct {
		Data any `json:"data"`
	}
	a, _ := testApp(t, WithModules(fnModule{"dynamic", func(r *Router) {
		Get(r, "/dynamic", func(*Context, *Empty) (*response, error) { return &response{}, nil }, Public())
	}}))
	props, _ := a.Endpoints()[0].RespSchema["properties"].(map[string]any)
	if schema, ok := props["data"].(map[string]any); !ok || schema == nil || len(schema) != 0 {
		t.Fatalf("data schema = %#v, want unrestricted JSON", props["data"])
	}
}
