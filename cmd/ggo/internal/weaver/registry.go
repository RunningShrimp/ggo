// Package weaver builds a low-cardinality telemetry registry for ggo docs.
package weaver

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"

	"github.com/RunningShrimp/ggo/analyzer"
	"github.com/RunningShrimp/ggo/cmd/ggo/internal/contract"
	"go.yaml.in/yaml/v3"
)

const Manifest = "file_format: definition_manifest/2.0\nschema_url: https://github.com/RunningShrimp/ggo/schemas/2.0.0\ndescription: gGo service telemetry.\nstability: development\n"

// Only examine telemetry declarations. Identifiers are valid DTO fields.
func dimension(v any, keys *regexp.Regexp) string {
	switch x := v.(type) {
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(x)) {
			item := x[k]
			if k == "x-otel-attributes" || k == "x-metric-labels" || k == "x-otel-metrics" {
				data, _ := json.Marshal(item)
				if hit := keys.Find(data); hit != nil {
					return string(hit)
				}
			} else if hit := dimension(item, keys); hit != "" {
				return hit
			}
		}
	case []any:
		for _, item := range x {
			if hit := dimension(item, keys); hit != "" {
				return hit
			}
		}
	}
	return ""
}

func findGoModDir(start string) (string, bool) {
	dir, err := filepath.Abs(start)
	if err != nil {
		return "", false
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, true
		}
		if parent := filepath.Dir(dir); parent == dir {
			return "", false
		} else {
			dir = parent
		}
	}
}

func Registry(raw any, eps []contract.Endpoint, startDir string) ([]byte, error) {
	if hit := dimension(raw, regexp.MustCompile(`(?i)"(user_id|order_id|request_id|trace_id|span_id|ip|email|token|user\.id|client\.address|enduser\.id|session\.id|url\.full)"`)); hit != "" {
		return nil, fmt.Errorf("GGO014: unbounded metric attribute %s", hit)
	}
	if modDir, ok := findGoModDir(startDir); ok {
		report, err := analyzer.Run(analyzer.Options{Root: modDir, Mode: analyzer.ModeAudit, MaxItems: math.MaxInt})
		if err != nil {
			return nil, err
		}
		for _, v := range report.Violations {
			if v.Rule == "GGO014" {
				return nil, fmt.Errorf("%s:%d GGO014: %s", v.Path, v.Line, v.Reason)
			}
		}
	}
	method, route := "GET", "/"
	if len(eps) > 0 {
		method, route = eps[0].Method, eps[0].Path
	}
	type attribute struct {
		ID, Type, Brief string
		Examples        []any
		Stability       string
	}
	attrs := []attribute{
		{"http.request.method", "string", "HTTP method.", []any{method}, "stable"},
		{"http.route", "string", "Matched route template.", []any{route}, "stable"},
		{"http.response.status_code", "int", "HTTP response status.", []any{200}, "stable"},
		{"rpc.system", "string", "RPC framework.", []any{"grpc"}, "development"},
		{"rpc.service", "string", "Registered RPC service.", []any{"Inventory"}, "development"},
		{"rpc.method", "string", "Declared RPC method.", []any{"GetStock"}, "development"},
		{"gen_ai.system", "string", "Configured provider.", []any{"local"}, "development"},
		{"gen_ai.request.model", "string", "Configured model name.", []any{"demo"}, "development"},
		{"gen_ai.usage.input_tokens", "int", "Input token count.", []any{32}, "development"},
		{"gen_ai.usage.output_tokens", "int", "Output token count.", []any{16}, "development"},
	}
	group := map[string]any{"id": "registry.ggo", "brief": "Service telemetry attributes.", "type": "attribute_group", "attributes": attrs}
	return yaml.Marshal(map[string]any{"groups": []any{group}})
}
