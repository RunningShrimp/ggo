package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/RunningShrimp/ggo/cmd/ggo/internal/contract"
)

func TestSmokeCallBlocksSSRFVectorsAndReservedHeaders(t *testing.T) {
	badURLs := []string{
		"http://169.254.169.254/", "http://[::ffff:169.254.169.254]/", "http://[::ffff:127.0.0.1]/",
		"file:///tmp/test", "gopher://localhost", "http://a@localhost", "http://localhost.example",
		"http://0.0.0.0", "http://[::]", "http://192.168.0.1", "http://10.0.0.2",
		"http://127.0.0.2", "http://localhost:0", "http://[::1%25lo0]",
		"http://127.0.0.1", "https://[::1]:443", "http://LOCALHOST.:80",
		"http://127.0.0.1:5432", "http://127.0.0.1:6379", "http://127.0.0.1:18888",
	}
	for _, bad := range badURLs {
		if _, err := validateLoopbackURL(bad, nil); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	allow := map[uint16]bool{80: true, 443: true, 5432: true}
	for _, ok := range []string{"http://127.0.0.1", "https://[::1]:443", "http://LOCALHOST.:80", "http://127.0.0.1:5432"} {
		if _, err := validateLoopbackURL(ok, allow); err != nil {
			t.Errorf("rejected allowed %s: %v", ok, err)
		}
	}
	if _, err := validateLoopbackURL("http://127.0.0.1:18080", nil); err != nil {
		t.Errorf("rejected ephemeral port: %v", err)
	}
	var extra, sent atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { extra.Add(1) }))
	defer sink.Close()
	t.Setenv("HTTP_PROXY", sink.URL)
	t.Setenv("ALL_PROXY", sink.URL)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		http.Redirect(w, r, sink.URL, http.StatusFound)
	}))
	defer server.Close()
	s := connect(t, WithRoot(t.TempDir()))
	cases := []map[string]any{
		{"method": "TRACE"},
		{"headers": map[string]string{"hOsT": "localhost"}},
		{"headers": map[string]string{"x-FORWARDED-for": "other"}},
		{"headers": map[string]string{"Forwarded": "for=1.2.3.4"}},
		{"headers": map[string]string{"X-Real-IP": "1.2.3.4"}},
		{"headers": map[string]string{"X-Forwarded-Host": "evil"}},
		{"headers": map[string]string{"X-Forwarded-Proto": "https"}},
		{"headers": map[string]string{"X-Forwarded-Port": "8443"}},
		{"headers": map[string]string{"X-Original-URL": "/admin"}},
		{"headers": map[string]string{"X-Rewrite-URL": "/admin"}},
		{"headers": map[string]string{"Connection": "keep-alive"}},
		{"headers": map[string]string{"Transfer-Encoding": "chunked"}},
		{"headers": map[string]string{"Upgrade": "websocket"}},
		{"headers": map[string]string{"X-GGo-Test-User": "admin"}},
		{"headers": map[string]string{"Tracestate": "a=b"}},
		{"headers": map[string]string{"Baggage": "k=v"}},
		{"headers": map[string]string{"Traceparent": "00-00-00-01"}},
		{"headers": map[string]string{"Proxy-Authorization": "Basic x"}},
		{"snapshot": "../outside.json"},
	}
	for _, args := range cases {
		args["url"] = server.URL
		if args["method"] == nil {
			args["method"] = "GET"
		}
		if text, failed := callText(t, s, "ggo_smoke_call", args); !failed {
			t.Errorf("accepted %v: %s", args, text)
		}
	}
	if sent.Load() != 0 {
		t.Fatal("invalid input sent a request")
	}
	target := strings.Replace(server.URL, "127.0.0.1", "LOCALHOST.", 1)
	text, failed := callText(t, s, "ggo_smoke_call", map[string]any{"url": target, "method": "GET"})
	var out struct{ Status int }
	if failed || json.Unmarshal([]byte(text), &out) != nil || out.Status != 302 ||
		extra.Load() != 0 || sent.Load() != 1 {
		t.Fatalf("proxy or redirect followed %s, calls=%d extras=%d", text, sent.Load(), extra.Load())
	}
}

func TestSmokeCallResponseContract(t *testing.T) {
	root := t.TempDir()
	snapshot := `{"openapi":"3.1.0","paths":{"/orders/{id}":{"get":{"security":[],"responses":{"200":{"content":{"application/json":{"schema":{"$ref":"#/components/schemas/Order"}}}}}}}},"components":{"schemas":{"Order":{"type":"object","required":["id"],"properties":{"id":{"type":"string"}}}}}}`
	if err := os.WriteFile(filepath.Join(root, "orders.json"), []byte(snapshot), 0o600); err != nil {
		t.Fatal(err)
	}
	var trace atomic.Value
	tp := regexp.MustCompile("^00-([0-9a-f]{32})-[0-9a-f]{16}-01$")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		matched := tp.FindStringSubmatch(r.Header.Get("traceparent"))
		if len(matched) != 2 {
			t.Error("invalid traceparent")
			return
		}
		trace.Store(matched[1])
		switch r.URL.Path {
		case "/orders/1":
			_, _ = fmt.Fprint(w, `{"id":"1"}`)
		case "/orders/2":
			_, _ = fmt.Fprint(w, `{"name":"2"}`)
		case "/orders/3":
			w.WriteHeader(409)
		case "/orders/4":
			_, _ = fmt.Fprint(w, strings.Repeat("a", 1<<20+1))
		}
	}))
	defer server.Close()
	s := connect(t, WithRoot(root), WithMaxChars(1024))
	for i := 1; i <= 4; i++ {
		args := map[string]any{
			"method": "GET", "url": fmt.Sprintf("%s/orders/%d", server.URL, i), "snapshot": "orders.json",
		}
		text, failed := callText(t, s, "ggo_smoke_call", args)
		var result struct {
			TraceID   string   `json:"trace_id"`
			Issues    []string `json:"contract_issues"`
			Truncated bool     `json:"truncated"`
		}
		if failed || len(text) > 1024 || json.Unmarshal([]byte(text), &result) != nil ||
			result.TraceID != trace.Load() {
			t.Fatalf("case %d: %s", i, text)
		}
		if i == 1 && len(result.Issues) != 0 ||
			i == 2 && !strings.Contains(strings.Join(result.Issues, " "), "id") ||
			i == 3 && !strings.Contains(strings.Join(result.Issues, " "), "409") ||
			i == 4 && !result.Truncated {
			t.Fatalf("contract %d: %s", i, text)
		}
	}
}

func TestCheckResponseRootNullableAndCatchAll(t *testing.T) {
	root := t.TempDir()
	snap := `{
		"openapi": "3.1.0",
		"paths": {
			"/": {
				"get": {
					"security": [],
					"responses": {
						"200": {
							"content": {
								"application/json": {
									"schema": {
										"type": ["object", "null"],
										"required": ["id"],
										"properties": {"id": {"type": "string"}}
									}
								}
							}
						}
					}
				}
			},
			"/files/{path...}": {
				"get": {
					"security": [],
					"responses": {
						"200": {
							"content": {
								"application/json": {
									"schema": {"type": "object", "required": ["kind"]}
								}
							}
						}
					}
				}
			},
			"/files/{id}": {
				"get": {
					"security": [],
					"responses": {
						"200": {
							"content": {
								"application/json": {
									"schema": {"type": "object", "required": ["id"]}
								}
							}
						}
					}
				}
			}
		}
	}`
	if err := os.WriteFile(filepath.Join(root, "snap.json"), []byte(snap), 0o600); err != nil {
		t.Fatal(err)
	}
	doc, _, _, err := contract.Load("snap.json", contract.LoadOptions{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if err := doc.CheckResponse("GET", "", 200, "application/json", []byte(`["not","obj"]`)); err == nil ||
		!strings.Contains(err.Error(), "unexpected top-level JSON type") {
		t.Fatalf("expected type error before required field check on root path, got %v", err)
	}
	if err := doc.CheckResponse("GET", "/", 200, "application/json", []byte(`null`)); err != nil {
		t.Fatalf("nullable [object,null] must accept null, got %v", err)
	}
	if err := doc.CheckResponse("GET", "/", 200, "application/json", []byte(`{}`)); err == nil {
		t.Fatal("non-null object missing required field must fail")
	}
	if err := doc.CheckResponse("GET", "/files/a/b/c.txt", 200, "application/json", []byte(`{"kind":"blob"}`)); err != nil {
		t.Fatalf("catch-all {path...} failed: %v", err)
	}
	if err := doc.CheckResponse("GET", "/files/a/b/c.txt", 200, "application/json", []byte(`{}`)); err == nil {
		t.Fatal("catch-all missing required field must fail")
	}
	// Single-segment /files/42 must prefer /files/{id} over /files/{path...}.
	if err := doc.CheckResponse("GET", "/files/42", 200, "application/json", []byte(`{"id":"42"}`)); err != nil {
		t.Fatalf("expected /files/{id} to beat /files/{path...}: %v", err)
	}
	// Resolve #/components/responses/$ref before checking response body.
	refSnap := `{
		"openapi": "3.1.0",
		"paths": {
			"/ref": {
				"get": {
					"security": [],
					"responses": {
						"200": {"$ref": "#/components/responses/ItemResp"}
					}
				}
			}
		},
		"components": {
			"responses": {
				"ItemResp": {
					"content": {
						"application/json": {
							"schema": {"type": "object", "required": ["id"]}
						}
					}
				}
			}
		}
	}`
	if err := os.WriteFile(filepath.Join(root, "ref.json"), []byte(refSnap), 0o600); err != nil {
		t.Fatal(err)
	}
	refDoc, _, _, err := contract.Load("ref.json", contract.LoadOptions{Root: root})
	if err != nil {
		t.Fatal(err)
	}
	if err := refDoc.CheckResponse("GET", "/ref", 200, "application/json", []byte(`{"id":"ok"}`)); err != nil {
		t.Fatalf("response $ref valid body failed: %v", err)
	}
	if err := refDoc.CheckResponse("GET", "/ref", 200, "application/json", []byte(`{}`)); err == nil {
		t.Fatal("response $ref missing required field must fail")
	}
}
