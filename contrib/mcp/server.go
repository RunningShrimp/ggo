// Package runtimemcp publishes opted-in httpx endpoints as MCP tools.
package runtimemcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TaskBridge is held by an authorized business handler. The adapter never
// submits tasks directly, including for calls originating on stdio.
type TaskBridge interface {
	Submit(ctx context.Context, tool string, input json.RawMessage) (string, error)
}

// AgentCardSpec describes the public discovery URL and agent capabilities.
type AgentCardSpec struct{ URL, Description string }

type config struct {
	srv           *httpx.Server
	name, version string
	mw            []spi.Middleware
	extract       func(context.Context, *http.Request) (contract.Credentials, error)
	card          *AgentCardSpec
	limit         int64
	timeout       time.Duration
}

// Option configures the adapter before the tool set is compiled.
type Option func(*config) error

// WithServer selects the source of endpoint metadata and invokers.
func WithServer(srv *httpx.Server) Option {
	return contract.CheckedOption(srv != nil, "mcp: nil server", func(c *config) { c.srv = srv })
}

// WithName sets the MCP implementation name.
func WithName(name string) Option {
	return contract.CheckedOption(strings.TrimSpace(name) != "", "mcp: empty name", func(c *config) { c.name = name })
}

// WithVersion sets the version used in MCP initialization and the agent card.
func WithVersion(version string) Option {
	return contract.CheckedOption(strings.TrimSpace(version) != "", "mcp: empty version", func(c *config) { c.version = version })
}

// WithMiddlewares wraps the raw call before the endpoint reauthenticates it.
// Install middleware that needs a verified identity on the httpx server.
func WithMiddlewares(mws ...spi.Middleware) Option {
	mws = slices.Clone(mws)
	valid := !slices.ContainsFunc(mws, func(m spi.Middleware) bool { return m == nil })
	return contract.CheckedOption(valid, "mcp: nil middleware", func(c *config) { c.mw = append(c.mw, mws...) })
}

// WithAuthExtractor supplies credentials from trusted transport metadata.
// The request is nil on stdio. The endpoint verifier still decides identity.
func WithAuthExtractor(fn func(context.Context, *http.Request) (contract.Credentials, error)) Option {
	return contract.CheckedOption(fn != nil, "mcp: nil extractor", func(c *config) { c.extract = fn })
}

// WithAgentCard opts in to discovery via AgentCardHandler.
func WithAgentCard(card AgentCardSpec) Option {
	return func(c *config) error { c.card = &card; return nil }
}

// WithMaxInputBytes limits tool arguments. The default is 256 KiB.
func WithMaxInputBytes(n int64) Option {
	return contract.CheckedOption(n > 0 && n <= int64(^uint(0)>>1)-frameOverhead, "mcp: invalid input limit", func(c *config) { c.limit = n })
}

// WithCallTimeout sets a per-call deadline. The default is 30 seconds.
func WithCallTimeout(d time.Duration) Option {
	return contract.CheckedOption(d > 0, "mcp: invalid timeout", func(c *config) { c.timeout = d })
}

const frameOverhead = 16 << 10

// Server holds the immutable tool registry and optional discovery document.
type Server struct {
	sdk           *mcp.Server
	handler, card http.Handler
	frameLimit    int
}

// Handler serves stateless Streamable HTTP requests.
func (s *Server) Handler() http.Handler { return s.handler }

// AgentCardHandler serves GET requests and returns 404 when disabled.
func (s *Server) AgentCardHandler() http.Handler { return s.card }

// RunStdio runs until EOF or cancellation and waits for the SDK to shut down.
func (s *Server) RunStdio(ctx context.Context) error {
	return s.sdk.Run(ctx, &mcp.StdioTransport{MaxLineLength: s.frameLimit})
}

// NewServer takes a snapshot without freezing routes, allowing the HTTP handler
// to be mounted on the very server that declared the tools.
func NewServer(opts ...Option) (*Server, error) {
	c := &config{name: "ggo", version: "2.0", limit: 256 << 10, timeout: 30 * time.Second}
	if err := contract.ApplyOptions(c, opts, "mcp: nil option"); err != nil {
		return nil, err
	}
	if c.srv == nil {
		return nil, errors.New("mcp: server required")
	}
	sdk := mcp.NewServer(&mcp.Implementation{Name: c.name, Version: c.version}, nil)
	tools := map[string]bool{}
	var published []httpx.EndpointMeta
	for _, ep := range c.srv.Endpoints() {
		if ep.MCPTool == nil {
			continue
		}
		name := ep.MCPTool.Name
		invoke, ok := c.srv.EndpointInvoker(ep.Method, ep.Pattern)
		if !ok || ep.Policy == contract.PolicyUnset || tools[name] || ep.ReqType == nil {
			return nil, fmt.Errorf("mcp: duplicate or unavailable tool %q", name)
		}
		plan, schema, err := compileInput(ep)
		if err != nil {
			return nil, fmt.Errorf("mcp: compile %s: %w", name, err)
		}
		tools[name] = true
		published = append(published, ep)
		call := spi.Chain(invoke, c.mw...)
		if call == nil {
			return nil, errors.New("mcp: nil invoker")
		}
		sdk.AddTool(&mcp.Tool{Name: name, Description: ep.MCPTool.Description, InputSchema: schema}, c.handler(name, plan, call))
	}
	card, err := c.agentCard(published)
	if err != nil {
		return nil, err
	}
	frameLimit := c.limit + frameOverhead
	transport := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return sdk }, &mcp.StreamableHTTPOptions{
		Stateless: true, PropagateRequestCancellation: true, MaxRequestBodyBytes: frameLimit,
	})
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := context.WithValue(r.Context(), requestKey{}, r)
		transport.ServeHTTP(w, r.WithContext(ctx))
	})
	return &Server{sdk: sdk, handler: http.NewCrossOriginProtection().Handler(h), card: card, frameLimit: int(frameLimit)}, nil
}
