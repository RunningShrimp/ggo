package weaver

import (
	"strings"
	"testing"
)

func TestRegistryNestedDimensions(t *testing.T) {
	raw := map[string]any{"object": []any{map[string]any{"x-otel-metrics": map[string]any{"attributes": map[string]any{"order_id": "string"}}}}}
	if _, err := Registry(raw, nil); err == nil || !strings.Contains(err.Error(), "GGO014") {
		t.Fatal(err)
	}
}
