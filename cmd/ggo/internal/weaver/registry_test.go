package weaver

import (
	"strings"
	"testing"
)

func TestRegistryNestedDimensions(t *testing.T) {
	for _, key := range []string{"order_id", "user.id", "client.address", "enduser.id", "session.id", "url.full"} {
		raw := map[string]any{"object": []any{map[string]any{"x-otel-metrics": map[string]any{"attributes": map[string]any{key: "string"}}}}}
		if _, err := Registry(raw, nil, t.TempDir()); err == nil || !strings.Contains(err.Error(), "GGO014") {
			t.Fatalf("%s: %v", key, err)
		}
	}
}
