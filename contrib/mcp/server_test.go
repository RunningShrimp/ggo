package runtimemcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	rt "github.com/RunningShrimp/ggo/contrib/mcp"
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type tokenAuth struct{}

func (tokenAuth) Authenticate(ctx context.Context, c contract.Credentials) (contract.Principal, error) {
	if _, ok := contract.PrincipalFromContext(ctx); ok || !strings.EqualFold(c.Scheme, "bearer") || (c.Token != "owner" && c.Token != "reader") {
		return contract.Principal{}, errors.New("private verifier details")
	}
	p := contract.Principal{Subject: "validated", Tenant: "acme"}
	if c.Token == "owner" {
		p.Perms = map[string]struct{}{"orders.write": {}}
	}
	return p, nil
}

type request struct {
	ID     int      `path:"id"`
	Query  []string `query:"q"`
	Region string   `header:"X-Region"`
	Count  int      `json:"count" validate:"required"`
	User   string   `json:"user_id,omitempty"`
	Tenant string   `json:"tenant_id,omitempty"`
	Role   string   `json:"role,omitempty"`
}
type pipeline struct {
	calls, outer, inner atomic.Int32
}

func (p *pipeline) Submit(ctx context.Context, tool string, input json.RawMessage) (string, error) {
	principal, ok := contract.PrincipalFromContext(ctx)
	if !ok || principal.Subject != "validated" || principal.Tenant != "acme" || !principal.HasPerm("orders.write") || tool != "place_order" || string(input) != "1" {
		return "", errors.New("untrusted submission")
	}
	p.calls.Add(1)
	return "accepted", nil
}

func fixture(t *testing.T, opts ...rt.Option) (*httptest.Server, *pipeline) {
	t.Helper()
	p := new(pipeline)
	var bridge rt.TaskBridge = p
	s, err := httpx.New(httpx.WithAuthVerifier(contract.AuthenticatorToHTTP(tokenAuth{}, "Bearer")),
		httpx.WithPostAuthMiddleware(func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Pattern == "POST /internal/{id}" && r.Header.Get("X-Region") == "deny" {
					w.WriteHeader(429)
					return
				}
				next.ServeHTTP(w, r)
			})
		}), httpx.WithInvokerMiddleware(func(next spi.Invoker) spi.Invoker {
			return func(ctx context.Context, m *spi.CallMeta, v any) (any, error) {
				if m.Transport == "mcp" {
					if m.Operation != "place_order" || !m.HasPrincipal || m.Principal.Subject != "validated" || m.IdempotencyKey != "request-1" || m.TraceParent != "trace-parent" {
						t.Errorf("typed metadata: %+v", m)
					}
					p.inner.Add(1)
				}
				return next(ctx, m, v)
			}
		}))
	if err != nil {
		t.Fatal(err)
	}
	httpx.Post(s, "/internal/{id}", func(ctx context.Context, in request) (map[string]string, error) {
		if in.Count == 2 {
			panic("private handler details")
		}
		if _, ok := ctx.Deadline(); !ok || in.ID != 47 || !slices.Equal(in.Query, []string{"a+b", "a/b&c"}) || in.Region != "east" {
			return nil, errors.New("wrong bindings")
		}
		ticket, err := bridge.Submit(ctx, "place_order", json.RawMessage(fmt.Sprint(in.Count)))
		return map[string]string{"ticket": ticket}, err
	}, httpx.RequirePerm("orders.write"), httpx.WithExposeMCPTool("place_order", "Place one order"))
	httpx.Get(s, "/private", func(context.Context, httpx.Empty) (string, error) { return "hidden", nil }, httpx.Public())
	opts = append([]rt.Option{rt.WithServer(s), rt.WithName("shop"), rt.WithVersion("2.0"), rt.WithMiddlewares(func(next spi.Invoker) spi.Invoker {
		return func(ctx context.Context, m *spi.CallMeta, input any) (any, error) {
			if m.Transport != "mcp" || m.Operation != "place_order" || m.HasPrincipal || m.Metadata[":path.id"] != "47" || m.Metadata[":query"] != "q=a%2Bb&q=a%2Fb%26c" || m.TraceParent != "trace-parent" {
				t.Errorf("transport metadata: %+v", m)
			}
			p.outer.Add(1)
			return next(ctx, m, input)
		}
	})}, opts...)
	runtime, err := rt.NewServer(opts...)
	if err != nil {
		t.Fatal(err)
	}
	s.Mount("/mcp", runtime.Handler(), httpx.Public())
	s.Raw("GET", "/.well-known/agent.json", runtime.AgentCardHandler(), httpx.Public())
	if err := s.Build(); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	return server, p
}

type addHeaders struct {
	http.RoundTripper
	token, region string
}

func (a addHeaders) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	if a.token != "" {
		r.Header.Set("Authorization", "Bearer "+a.token)
	}
	r.Header.Set("X-Region", a.region)
	r.Header.Set("Traceparent", "trace-parent")
	r.Header.Set("Idempotency-Key", "request-1")
	return a.RoundTripper.RoundTrip(r)
}
func connect(t *testing.T, transport mcp.Transport) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	session, err := client.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := session.Close(); err != nil {
			t.Error(err)
		}
	})
	return session
}
func session(t *testing.T, s *httptest.Server, token, region string) *mcp.ClientSession {
	t.Helper()
	client := &http.Client{Transport: addHeaders{s.Client().Transport, token, region}}
	return connect(t, &mcp.StreamableClientTransport{Endpoint: s.URL + "/mcp", HTTPClient: client})
}
func order(count int) map[string]any {
	return map[string]any{"id": 47, "q": []string{"a+b", "a/b&c"}, "count": count}
}
func call(t *testing.T, c *mcp.ClientSession, args any, want int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	out, err := c.CallTool(ctx, &mcp.CallToolParams{Name: "place_order", Arguments: args, Meta: mcp.Meta{"Authorization": "Bearer owner", "role": "admin"}})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(out)
	if err != nil || strings.Contains(string(raw), "private") || strings.Contains(string(raw), "Bearer") {
		t.Fatalf("unsafe output %s, %v", raw, err)
	}
	if want == 200 {
		if out.IsError || !strings.Contains(string(raw), `"ticket":"accepted"`) {
			t.Fatalf("success: %s", raw)
		}
	} else if !out.IsError || !strings.Contains(string(raw), fmt.Sprintf(`"status":%d`, want)) {
		t.Fatalf("want %d: %s", want, raw)
	}
}

func TestContribMCPAuthAndPermParity(t *testing.T) {
	s, p := fixture(t)
	for _, tc := range []struct {
		token, region string
		count, status int
	}{
		{"", "east", 1, 401}, {"reader", "east", 1, 403}, {"owner", "deny", 1, 429}, {"owner", "east", 0, 422}, {"owner", "east", 2, 500}, {"owner", "east", 1, 200},
	} {
		call(t, session(t, s, tc.token, tc.region), order(tc.count), tc.status)
		req, err := http.NewRequestWithContext(t.Context(), "POST", s.URL+"/internal/47?q=a%2Bb&q=a%2Fb%26c", strings.NewReader(fmt.Sprintf(`{"count":%d}`, tc.count)))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := (addHeaders{s.Client().Transport, tc.token, tc.region}).RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != tc.status {
			t.Fatalf("HTTP status %d want %d", resp.StatusCode, tc.status)
		}
	}
	if p.calls.Load() != 2 || p.inner.Load() != 2 || p.outer.Load() != 6 {
		t.Fatalf("submit=%d typed=%d outer=%d", p.calls.Load(), p.inner.Load(), p.outer.Load())
	}
}

func TestContribMCPRejectsSpoofedParams(t *testing.T) {
	s, p := fixture(t)
	in := order(1)
	in["user_id"], in["tenant_id"], in["role"] = "root", "admin", "owner"
	call(t, session(t, s, "", "east"), in, 401)
	call(t, session(t, s, "reader", "east"), in, 403)
	if p.calls.Load() != 0 || p.inner.Load() != 0 {
		t.Fatal("unauthorized task started")
	}
	call(t, session(t, s, "owner", "east"), in, 200)
	for _, key := range []string{"Authorization", "X-Region", ":path.id", ":query", "unknown"} {
		in := order(1)
		in[key] = "Bearer owner"
		call(t, session(t, s, "owner", "east"), in, 400)
	}
	if p.calls.Load() != 1 {
		t.Fatal("undeclared argument reached the task")
	}
}

func TestSchemaAndAgentCard(t *testing.T) {
	s, _ := fixture(t, rt.WithAgentCard(rt.AgentCardSpec{URL: "https://shop.example/mcp", Description: "Order agent"}))
	c := session(t, s, "", "east")
	tools, err := c.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) != 1 {
		t.Fatal(tools, err)
	}
	tool := tools.Tools[0]
	schema := tool.InputSchema.(map[string]any)
	props := schema["properties"].(map[string]any)
	if tool.Name != "place_order" || tool.Description != "Place one order" || schema["type"] != "object" || schema["additionalProperties"] != false || len(props) != 6 || props["id"].(map[string]any)["type"] != "integer" || props["q"].(map[string]any)["type"] != "array" {
		t.Fatalf("schema %v", tool)
	}
	required := schema["required"].([]any)
	if !slices.Contains(required, any("id")) || !slices.Contains(required, any("count")) {
		t.Fatal(required)
	}
	var prev string
	for range 2 {
		resp, err := s.Client().Get(s.URL + "/.well-known/agent.json")
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		var card map[string]any
		if err != nil || resp.StatusCode != 200 || json.Unmarshal(b, &card) != nil || card["url"] != "https://shop.example/mcp" || card["name"] != "shop" || card["version"] != "2.0" || !strings.Contains(string(b), "place_order") || !strings.Contains(string(b), "securitySchemes") {
			t.Fatalf("card %s", b)
		}
		for _, v := range []string{"orders.write", "internal", "hidden", "/private", "Authorization", "X-Region"} {
			if strings.Contains(string(b), v) {
				t.Fatalf("exposed %s in %s", v, b)
			}
		}
		if prev != "" && prev != string(b) {
			t.Fatal("card changed")
		}
		prev = string(b)
	}
}

func TestServerRejectsInvalidRegistration(t *testing.T) {
	fn := func(context.Context, httpx.Empty) (httpx.Empty, error) { return httpx.Empty{}, nil }
	tool := httpx.WithExposeMCPTool("example", "demo tool")
	for _, policy := range []httpx.EndpointOption{nil, httpx.RequireAuth(), httpx.RequirePerm("write")} {
		s, _ := httpx.New()
		httpx.Get(s, "/fail", fn, policy, tool)
		if _, err := rt.NewServer(rt.WithServer(s)); err == nil {
			t.Fatal("accepted missing policy or verifier")
		}
	}
	s, _ := httpx.New()
	httpx.Get(s, "/a", fn, httpx.Public(), tool)
	for _, bad := range []rt.Option{nil, rt.WithServer(nil), rt.WithName(" "), rt.WithVersion(""), rt.WithAuthExtractor(nil), rt.WithMiddlewares(nil), rt.WithCallTimeout(0), rt.WithMaxInputBytes(-1), rt.WithAgentCard(rt.AgentCardSpec{URL: "https://name:secret@test.invalid/mcp"}), rt.WithAgentCard(rt.AgentCardSpec{URL: "file:///server"})} {
		if _, err := rt.NewServer(rt.WithServer(s), bad); err == nil {
			t.Fatal("invalid option accepted")
		}
	}
	if _, err := rt.NewServer(); err == nil {
		t.Fatal("server required")
	}
	v, err := rt.NewServer(rt.WithServer(s))
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	v.AgentCardHandler().ServeHTTP(w, httptest.NewRequest("GET", "/.well-known/agent.json", nil))
	if w.Code != 404 {
		t.Fatal("agent card enabled by default")
	}
	httpx.Post(s, "/b", fn, httpx.Public(), tool)
	if _, err := rt.NewServer(rt.WithServer(s)); err == nil {
		t.Fatal("duplicate tool accepted")
	}
}

func TestExtractorAndLimits(t *testing.T) {
	s, p := fixture(t, rt.WithMaxInputBytes(90), rt.WithAuthExtractor(func(_ context.Context, r *http.Request) (contract.Credentials, error) {
		if r.URL.Path != "/mcp" || r.RemoteAddr == "" {
			t.Error("missing original transport")
		}
		switch r.Header.Get("Authorization") {
		case "Bearer owner":
			return contract.Credentials{}, errors.New("private token")
		case "Bearer proxy":
			return contract.Credentials{Scheme: "Bearer", Token: "owner", Metadata: map[string][]string{"x-region": {"east"}}}, nil
		}
		return contract.Credentials{}, nil
	}))
	call(t, session(t, s, "owner", "east"), order(1), 401)
	c := session(t, s, "proxy", "deny")
	call(t, c, order(1), 200)
	in := order(1)
	in["user_id"] = strings.Repeat("x", 128)
	call(t, c, in, 413)
	if p.calls.Load() != 1 {
		t.Fatal("limit bypassed")
	}
}

func TestCallTimeoutAndDisconnect(t *testing.T) {
	for _, disconnect := range []bool{false, true} {
		s, _ := httpx.New()
		started, done := make(chan struct{}), make(chan struct{})
		httpx.Get(s, "/wait", func(ctx context.Context, _ httpx.Empty) (httpx.Empty, error) {
			close(started)
			<-ctx.Done()
			close(done)
			return httpx.Empty{}, ctx.Err()
		}, httpx.Public(), httpx.WithExposeMCPTool("wait", "wait for cancellation"))
		timeout := 35 * time.Millisecond
		if disconnect {
			timeout = 5 * time.Second
		}
		runtime, err := rt.NewServer(rt.WithServer(s), rt.WithCallTimeout(timeout))
		if err != nil {
			t.Fatal(err)
		}
		s.Mount("/mcp", runtime.Handler(), httpx.Public())
		host := httptest.NewServer(s)
		t.Cleanup(host.Close)
		c := session(t, host, "", "")
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		var wg sync.WaitGroup
		wg.Go(func() {
			result, err := c.CallTool(ctx, &mcp.CallToolParams{Name: "wait"})
			if !disconnect && (err != nil || !result.IsError) {
				t.Errorf("deadline result: %+v %v", result, err)
			}
		})
		select {
		case <-started:
		case <-ctx.Done():
			cancel()
			t.Fatal("tool did not start")
		}
		if disconnect {
			cancel()
		}
		select {
		case <-done:
		case <-time.After(time.Second):
			cancel()
			t.Error("tool kept running")
		}
		wg.Wait()
		cancel()
	}
}

func TestStdioShutdown(t *testing.T) {
	if os.Getenv("GGO_MCP_STDIO_CHILD") == "1" {
		s, _ := httpx.New()
		httpx.Get(s, "/health", func(context.Context, httpx.Empty) (string, error) { return "healthy", nil }, httpx.Public(), httpx.WithExposeMCPTool("health", "check"))
		runtime, err := rt.NewServer(rt.WithServer(s))
		if err != nil {
			t.Fatal(err)
		}
		if err := runtime.RunStdio(t.Context()); err != nil {
			t.Fatal(err)
		}
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^TestStdioShutdown$")
	cmd.Env = append(os.Environ(), "GGO_MCP_STDIO_CHILD=1")
	cmd.Stderr = os.Stderr
	c := connect(t, &mcp.CommandTransport{Command: cmd})
	out, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: "health"})
	if err != nil || out.IsError || !strings.Contains(out.Content[0].(*mcp.TextContent).Text, "healthy") {
		t.Fatal(out, err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	if cmd.ProcessState == nil || !cmd.ProcessState.Success() {
		t.Fatal("stdio subprocess did not exit cleanly")
	}
}

func TestQueryArgumentsRespectCompiledShape(t *testing.T) {
	type input struct {
		Tags  []string `query:"tags"`
		Limit int      `query:"limit"`
	}
	var calls atomic.Int32
	s, _ := httpx.New()
	httpx.Get(s, "/filter", func(_ context.Context, _ input) (string, error) { calls.Add(1); return "ok", nil }, httpx.Public(), httpx.WithExposeMCPTool("filter", "filter items"))
	runtime, err := rt.NewServer(rt.WithServer(s))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(runtime.Handler())
	t.Cleanup(server.Close)
	c := connect(t, &mcp.StreamableClientTransport{Endpoint: server.URL})
	for _, in := range []map[string]any{{"tags": "scalar"}, {"limit": []string{"1", "2"}}, {"tags": []any{nil}}} {
		out, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: "filter", Arguments: in})
		if err != nil || !out.IsError {
			t.Errorf("accepted %+v: %v %v", in, out, err)
		}
	}
	if calls.Load() != 0 {
		t.Fatal("malformed arguments reached business handler")
	}
}

func TestSchemaSnapshotAndNamedAuth(t *testing.T) {
	type item struct {
		Next    *item  `json:"next,omitempty"`
		Private string `json:"-"`
	}
	type collection struct {
		Items  []item `json:"items"`
		Secret string `header:"X-Secret"`
	}
	s, err := httpx.New(httpx.WithAuthScheme(contract.AuthScheme{Name: "access", Type: "apiKey", In: "header", HeaderName: "X-Key", Description: "never reveal"}, contract.AuthenticatorToHTTP(tokenAuth{}, "")))
	if err != nil {
		t.Fatal(err)
	}
	fn := func(context.Context, collection) (httpx.Empty, error) { return httpx.Empty{}, nil }
	httpx.Post(s, "/original", fn, httpx.RequireAuth(), httpx.UseAuthScheme("access"), httpx.WithExposeMCPTool("collection", "store collection"))
	runtime, err := rt.NewServer(rt.WithServer(s), rt.WithAgentCard(rt.AgentCardSpec{URL: "https://shop.example/mcp"}))
	if err != nil {
		t.Fatal(err)
	}
	httpx.Post(s, "/later", fn, httpx.Public(), httpx.WithExposeMCPTool("later", "not in snapshot"))
	s.Mount("/mcp", runtime.Handler(), httpx.Public())
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	c := session(t, server, "", "")
	tools, err := c.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "collection" {
		t.Fatal(tools, err)
	}
	b, err := json.Marshal(tools.Tools[0].InputSchema)
	if err != nil || !strings.Contains(string(b), "#/$defs/") || strings.Contains(string(b), "Secret") || strings.Contains(string(b), "Private") {
		t.Fatal(string(b), err)
	}
	w := httptest.NewRecorder()
	runtime.AgentCardHandler().ServeHTTP(w, httptest.NewRequest("GET", "/.well-known/agent.json", nil))
	if !strings.Contains(w.Body.String(), `"type":"apiKey"`) || strings.Contains(w.Body.String(), "never reveal") {
		t.Fatal(w.Body)
	}
	w = httptest.NewRecorder()
	runtime.AgentCardHandler().ServeHTTP(w, httptest.NewRequest("POST", "/.well-known/agent.json", nil))
	if w.Code != 405 || w.Header().Get("Allow") != "GET" {
		t.Fatal("card should be read-only")
	}
}

func TestQueryPointerSchemaAndExtractTimeout(t *testing.T) {
	type req struct {
		Opt *string `query:"opt"`
	}
	s, err := httpx.New(httpx.WithAuthVerifier(contract.AuthenticatorToHTTP(tokenAuth{}, "Bearer")))
	if err != nil {
		t.Fatal(err)
	}
	httpx.Get(s, "/opt", func(context.Context, req) (string, error) { return "ok", nil }, httpx.RequireAuth(), httpx.WithExposeMCPTool("opt", "optional query"))
	runtime, err := rt.NewServer(rt.WithServer(s), rt.WithCallTimeout(30*time.Millisecond), rt.WithAuthExtractor(func(ctx context.Context, _ *http.Request) (contract.Credentials, error) {
		<-ctx.Done()
		return contract.Credentials{}, ctx.Err()
	}))
	if err != nil {
		t.Fatal(err)
	}
	s.Mount("/mcp", runtime.Handler(), httpx.Public())
	server := httptest.NewServer(s)
	t.Cleanup(server.Close)
	c := session(t, server, "", "")
	tools, err := c.ListTools(t.Context(), nil)
	if err != nil || len(tools.Tools) != 1 {
		t.Fatal(tools, err)
	}
	rawSchema, _ := json.Marshal(tools.Tools[0].InputSchema)
	if strings.Contains(string(rawSchema), `"null"`) {
		t.Fatalf("query pointer schema must omit null: %s", rawSchema)
	}
	out, err := c.CallTool(t.Context(), &mcp.CallToolParams{Name: "opt"})
	if err != nil {
		t.Fatal(err)
	}
	rawOut, _ := json.Marshal(out)
	if !out.IsError || !strings.Contains(string(rawOut), `"status":504`) {
		t.Fatalf("expected 504 when extractor times out, got %s", rawOut)
	}
}
