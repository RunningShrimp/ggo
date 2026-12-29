package main

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

func workspaceFixture(t *testing.T, modules map[string]string) string {
	t.Helper()
	t.Setenv("GOWORK", "off")
	t.Setenv("GOPROXY", "off")
	dir := t.TempDir()
	work := "go 1.26.0\n\nuse (\n"
	for sub, path := range modules {
		writeAdapterFile(t, dir, filepath.Join(sub, "go.mod"), "module "+path+"\n\ngo 1.26.0\n")
		work += "\t./" + sub + "\n"
	}
	writeAdapterFile(t, dir, "go.work", work+")\n")
	return dir
}

func TestMapWorkspace_RoutesAndDeps(t *testing.T) {
	mods := map[string]string{
		"order":     "shop.test/order",
		"framework": "github.com/RunningShrimp/ggo",
	}
	dir := workspaceFixture(t, mods)
	for path, code := range map[string]string{
		"framework/core/httpx/httpx.go": `package httpx
type Server struct{}
type Group struct{}
type EndpointOption any
func (*Server) Group(prefix string, mws ...any) *Group { return &Group{} }
func (*Group) Group(prefix string, mws ...any) *Group { return &Group{} }
func (*Server) Mount(prefix string, h any, opts ...EndpointOption) {}
func Get(r any, path string, handler any, opts ...EndpointOption) {}
func Post(r any, path string, handler any, opts ...EndpointOption) {}
func Public() EndpointOption { return nil }
func RequireAuth() EndpointOption { return nil }
type Failure struct{ Status int; Code string }
func Errors(errs ...Failure) EndpointOption { return nil }
`,
		"order/spoof/spoof.go": `package spoof
func Public() any { return nil }
`,
		"order/logic/place.go": `package logic
func Place() {}
`,
		"order/server.go": `package order
import (
	_ "shop.test/order/logic"
	"shop.test/order/spoof"
	"github.com/RunningShrimp/ggo/core/httpx"
)
func serve(s *httpx.Server) {
	nested := s.Group("/api").Group("/v1")
	baseOpts := []httpx.EndpointOption{httpx.Errors(httpx.Failure{Status: 409, Code: "conflict"})}
	httpx.Get(nested, "/orders", nil, append(baseOpts, httpx.RequireAuth())...)
	httpx.Post(s.Group("/api").Group("/v1"), "/items", nil, httpx.Public())
	httpx.Get(s, "/spoofed", nil, spoof.Public())
	s.Mount("/docs/", nil, httpx.RequireAuth())
}
`,
	} {
		writeAdapterFile(t, dir, path, code)
	}
	snap := writeFixtureSnapshot(t, map[string]any{
		"openapi": "3.1.0",
		"paths": map[string]any{
			"/api/v1/orders": map[string]any{"get": map[string]any{"security": []any{map[string]any{"bearer": []any{}}}}},
			"/api/v1/items":  map[string]any{"post": map[string]any{"security": []any{}}},
			"/spoofed":       map[string]any{"get": map[string]any{"security": []any{}}},
		},
		"components": map[string]any{"securitySchemes": map[string]any{"bearer": map[string]any{"type": "http"}}},
	})
	var rc int
	out := captureStdout(t, func() {
		rc = run([]string{
			"map", "--workspace", "--root=" + filepath.Join(dir, "order", "logic"),
			"--snapshot=" + snap, "--compact",
		})
	})
	var rep struct {
		Count     int `json:"count"`
		Endpoints []struct {
			Method string `json:"method"`
			Path   string `json:"path"`
			Policy string `json:"policy"`
			Errors []struct {
				Status int    `json:"status"`
				Code   string `json:"code"`
			} `json:"errors"`
		} `json:"endpoints"`
		Dependencies   map[string][]string `json:"dependencies"`
		Reconciliation *struct {
			MissingInSnapshot []string `json:"missing_in_snapshot"`
			MissingInCode     []string `json:"missing_in_code"`
		} `json:"reconciliation"`
	}
	if rc != 0 || json.Unmarshal([]byte(out), &rep) != nil {
		t.Fatalf("map rc=%d: %s", rc, out)
	}
	if rep.Count != 4 || len(rep.Endpoints) != 4 {
		t.Fatalf("expected 4 endpoints, got %s", out)
	}
	if !slices.Contains(rep.Dependencies["shop.test/order"], "shop.test/order/logic") {
		t.Fatalf("missing internal dep in %+v", rep.Dependencies)
	}
	if rep.Reconciliation == nil || len(rep.Reconciliation.MissingInSnapshot) != 0 ||
		len(rep.Reconciliation.MissingInCode) != 0 {
		t.Fatalf("MOUNT must be skipped during reconciliation: %+v", rep.Reconciliation)
	}
	seen := map[string]string{}
	var orderErrCount int
	for _, ep := range rep.Endpoints {
		seen[ep.Method+" "+ep.Path] = ep.Policy
		if ep.Path == "/api/v1/orders" {
			orderErrCount = len(ep.Errors)
		}
	}
	if seen["GET /api/v1/orders"] != "RequireAuth" || orderErrCount != 1 {
		t.Fatalf("append/chain group failed: %s", out)
	}
	if seen["POST /api/v1/items"] != "Public" {
		t.Fatalf("inline chained group failed: %s", out)
	}
	if seen["GET /spoofed"] != "" {
		t.Fatalf("non-httpx Public() spoofed auth policy: %s", out)
	}
	if seen["MOUNT /docs/"] != "RequireAuth" {
		t.Fatalf("missing mount route: %s", out)
	}
}

func TestCheckWorkspace_MultiModuleDiff(t *testing.T) {
	mods := map[string]string{
		".":         "fleet.test/root",
		"consumer":  "fleet.test/consumer",
		"shared":    "fleet.test/shared",
		"unrelated": "fleet.test/unrelated",
	}
	dir := workspaceFixture(t, mods)
	for sub := range mods {
		code := "package app\n"
		if sub == "consumer" {
			mod := "module fleet.test/consumer\n\ngo 1.26.0\n\nrequire fleet.test/shared v0.0.0\n"
			writeAdapterFile(t, dir, "consumer/go.mod", mod)
			code += "import _ \"fleet.test/shared\"\n"
		}
		writeAdapterFile(t, dir, filepath.Join(sub, "app.go"), code+"func init(){}\n")
	}
	gitCmds := [][]string{
		{"init", "-q"},
		{"add", "."},
		{"-c", "user.name=ggo", "-c", "user.email=ggo@example.test", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "initial"},
	}
	for _, args := range gitCmds {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v %s", args, err, out)
		}
	}
	writeAdapterFile(t, dir, "shared/app.go", "package app\nfunc init(){ println(1) }\n")
	cases := map[string][]string{
		"diff":  {"fleet.test/consumer", "fleet.test/shared"},
		"audit": {"fleet.test/consumer", "fleet.test/root", "fleet.test/shared", "fleet.test/unrelated"},
	}
	for mode, want := range cases {
		var rc int
		out := captureStdout(t, func() {
			rc = run([]string{"check", "--mode=" + mode, "--workspace", "--format=json", "--root=" + filepath.Join(dir, "shared")})
		})
		var rep struct {
			Violations []struct{ Rule, Module string }
		}
		if rc != 1 || json.Unmarshal([]byte(out), &rep) != nil {
			t.Fatalf("%s rc=%d, %s", mode, rc, out)
		}
		var found []string
		for _, v := range rep.Violations {
			if v.Rule != "GGO003" {
				t.Fatalf("unexpected diagnostic %s", out)
			}
			found = append(found, v.Module)
		}
		slices.Sort(found)
		if !slices.Equal(found, want) {
			t.Fatalf("%s: want %v, got %v (%s)", mode, want, found, out)
		}
	}
}
