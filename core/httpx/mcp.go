package httpx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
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
	s.mu.Lock()
	eps := slices.Clone(s.endpoints)
	s.mu.Unlock()
	for _, ep := range eps {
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
			escaped := slices.Clone(path)
			for i, segment := range path {
				if strings.HasPrefix(segment, "{") && strings.HasSuffix(segment, "}") {
					name := strings.TrimSuffix(segment[1:len(segment)-1], "...")
					val := m.Metadata[":path."+name]
					path[i] = val
					escaped[i] = url.PathEscape(val)
				}
			}
			req, err := http.NewRequestWithContext(ctx, method, "/", bytes.NewReader(body))
			if err != nil {
				return nil, err
			}
			rawPath := strings.Join(path, "/")
			escPath := strings.Join(escaped, "/")
			req.URL = &url.URL{Path: rawPath, RawQuery: m.Metadata[":query"]}
			if escPath != rawPath {
				req.URL.RawPath = escPath
			}
			req.Pattern = method + " " + pattern
			for _, key := range slices.Sorted(maps.Keys(m.Metadata)) {
				value := m.Metadata[key]
				if name, ok := strings.CutPrefix(key, ":path."); ok {
					req.SetPathValue(name, value)
				} else if !strings.HasPrefix(key, ":") {
					req.Header.Set(key, value)
				}
			}
			req.Header.Set("Content-Type", "application/json")
			if m.TraceParent != "" {
				req.Header.Set("Traceparent", m.TraceParent)
			}
			if m.IdempotencyKey != "" {
				req.Header.Set("Idempotency-Key", m.IdempotencyKey)
			}
			w := &toolReply{header: make(http.Header)}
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
