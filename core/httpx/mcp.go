package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
)

// MCPToolMeta names an explicitly exposed typed route.
type MCPToolMeta struct{ Name, Description string }

var mcpToolNameRe = regexp.MustCompile("^[a-z][a-z0-9_]{0,63}$")

func WithExposeMCPTool(name, desc string) EndpointOption {
	return contract.CheckedOption(mcpToolNameRe.MatchString(name) && strings.TrimSpace(desc) != "", "httpx: invalid MCP tool", func(ep *endpoint) { ep.MCPTool = &MCPToolMeta{name, desc} })
}

type toolKey struct{}
type toolReply struct {
	header http.Header
	body   json.RawMessage
	status int
}

func (w *toolReply) Header() http.Header { return w.header }
func (w *toolReply) WriteHeader(n int) {
	if w.status == 0 {
		w.status = n
	}
}
func (w *toolReply) Write(b []byte) (int, error) {
	w.WriteHeader(200)
	if int64(len(b)) > defaultMaxBodyBytes-int64(len(w.body)) {
		w.status = 500
		return 0, errors.New("httpx: tool reply too large")
	}
	w.body = append(w.body, b...)
	return len(b), nil
}

type toolStatus int

func (s toolStatus) HTTPStatus() int { return int(s) }
func (s toolStatus) Error() string   { return http.StatusText(int(s)) }

// EndpointInvoker resolves an explicitly exposed endpoint without freezing
// registration. The returned invoker runs the exact compiled handler, never
// dispatching the caller's path to a potentially different route.
func (s *Server) EndpointInvoker(method, pattern string) (spi.Invoker, bool) {
	for _, ep := range s.endpoints {
		if ep.Method != method || ep.Pattern != pattern || ep.MCPTool == nil || ep.raw || ep.Policy == contract.PolicyUnset {
			continue
		}
		probe := endpoint{EndpointMeta: ep.EndpointMeta}
		if s.bindVerifier(&probe) != nil {
			return nil, false
		}
		return func(ctx context.Context, m *spi.CallMeta, input any) (any, error) {
			if err := s.Build(); err != nil {
				return nil, err
			}
			body, ok := input.([]byte)
			if !ok || m == nil || ep.tool == nil {
				return nil, toolStatus(400)
			}
			ctx = context.WithValue(contract.ClearPrincipal(ctx), toolKey{}, ep)
			path := strings.Split(pattern, "/")
			for i, segment := range path {
				if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
					name := strings.TrimSuffix(segment[1:len(segment)-1], "...")
					path[i] = url.PathEscape(m.Metadata[":path."+name])
				}
			}
			req, err := http.NewRequestWithContext(ctx, method, strings.Join(path, "/"), bytes.NewReader(body))
			if err != nil {
				return nil, err
			}
			req.Pattern = method + " " + pattern
			req.URL.RawQuery = m.Metadata[":query"]
			for key, value := range m.Metadata {
				if name, ok := strings.CutPrefix(key, ":path."); ok {
					req.SetPathValue(name, value)
				} else if !strings.HasPrefix(key, ":") {
					req.Header.Set(key, value)
				}
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Traceparent", m.TraceParent)
			w := &toolReply{header: make(http.Header)}
			if ep.MaxBodyBytes > 0 {
				req.Body = http.MaxBytesReader(w, req.Body, ep.MaxBodyBytes)
			}
			ep.tool.ServeHTTP(w, req)
			if w.status == 0 {
				return nil, toolStatus(500)
			}
			if w.status < 200 || w.status >= 300 {
				return nil, toolStatus(w.status)
			}
			return w.body, nil
		}, true
	}
	return nil, false
}
