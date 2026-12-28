package runtimemcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type requestKey struct{}

func (c *config) handler(name string, plan inputPlan, invoke spi.Invoker) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (result *mcp.CallToolResult, err error) {
		defer func() {
			if recover() != nil {
				result, err = failure(500), nil
			}
		}()
		raw := req.Params.Arguments
		if int64(len(raw)) > c.limit {
			return failure(413), nil
		}
		ctx, cancel := context.WithTimeout(contract.ClearPrincipal(ctx), c.timeout)
		defer cancel()
		r, _ := ctx.Value(requestKey{}).(*http.Request)
		if r != nil {
			// Older protocol versions detach the SDK session from the originating POST.
			defer context.AfterFunc(r.Context(), cancel)()
		}
		headers, err := c.headers(ctx, r)
		if err != nil {
			if ctx.Err() != nil {
				return failure(504), nil
			}
			return failure(401), nil
		}
		body, err := plan.bind(raw, headers)
		if err != nil {
			return failure(400), nil
		}
		meta := &spi.CallMeta{Transport: "mcp", Operation: name, Metadata: headers, TraceParent: headers["traceparent"], IdempotencyKey: headers["idempotency-key"]}
		if ctx.Err() != nil {
			return failure(504), nil
		}
		out, err := invoke(ctx, meta, body)
		if err != nil {
			if e, ok := errors.AsType[interface {
				error
				HTTPStatus() int
			}](err); ok {
				return failure(e.HTTPStatus()), nil
			}
			_, status := contract.ResolveError(err, nil)
			return failure(status), nil
		}
		data, ok := out.(json.RawMessage)
		if !ok {
			return failure(500), nil
		}
		data = bytes.TrimSpace(data)
		if len(data) == 0 {
			data = json.RawMessage("null")
		}
		if !json.Valid(data) {
			return failure(500), nil
		}
		result = &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(data)}}}
		if data[0] == '{' {
			result.StructuredContent = data
		}
		return result, nil
	}
}

// Only actual transport headers and the extractor can supply credentials.
// Client-supplied JSON-RPC _meta is never promoted to transport metadata.
func (c *config) headers(ctx context.Context, r *http.Request) (map[string]string, error) {
	h := map[string]string{}
	if r != nil {
		for k, vs := range r.Header {
			key := strings.ToLower(k)
			if c.extract == nil || key == "traceparent" || key == "idempotency-key" || key == "x-request-id" {
				if len(vs) > 0 && !strings.HasPrefix(key, ":") {
					h[key] = vs[0]
				}
			}
		}
	}
	if c.extract == nil {
		return h, nil
	}
	if r != nil {
		r = r.Clone(ctx)
		r.Body = http.NoBody
	}
	creds, err := c.extract(ctx, r)
	if err != nil {
		return nil, err
	}
	for k, vs := range creds.Metadata {
		if len(vs) > 0 && !strings.HasPrefix(k, ":") {
			h[strings.ToLower(k)] = vs[0]
		}
	}
	if creds.Scheme != "" && creds.Token != "" {
		h["authorization"] = creds.Scheme + " " + creds.Token
	}
	return h, nil
}

func failure(status int) *mcp.CallToolResult {
	return &mcp.CallToolResult{
		IsError:           true,
		Content:           []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("%d %s", status, http.StatusText(status))}},
		StructuredContent: map[string]int{"status": status},
	}
}

type binding struct {
	source string
	list   bool
}
type inputPlan map[string]binding

func (p inputPlan) bind(raw json.RawMessage, h map[string]string) ([]byte, error) {
	obj := map[string]json.RawMessage{}
	if len(raw) > 0 && json.Unmarshal(raw, &obj) != nil || obj == nil {
		return nil, errors.New("mcp: expected object")
	}
	query := url.Values{}
	for name, v := range obj {
		field := p[name]
		switch field.source {
		case "json":
			continue
		case "path", "query":
			delete(obj, name)
		default:
			return nil, errors.New("mcp: undeclared argument")
		}
		if field.list {
			var values []any
			if v[0] != '[' || json.Unmarshal(v, &values) != nil {
				return nil, errors.New("mcp: expected query array")
			}
			for _, value := range values {
				str, ok := value.(string)
				if !ok {
					return nil, errors.New("mcp: expected query string")
				}
				query.Add(name, str)
			}
			continue
		}
		value := string(v)
		if v[0] == '"' {
			if err := json.Unmarshal(v, &value); err != nil {
				return nil, err
			}
		} else if v[0] == '{' || v[0] == '[' || value == "null" {
			return nil, errors.New("mcp: expected scalar")
		}
		if field.source == "path" {
			h[":path."+name] = value
		} else {
			query.Set(name, value)
		}
	}
	for name, field := range p {
		if field.source == "path" && h[":path."+name] == "" {
			return nil, errors.New("mcp: missing path argument")
		}
	}
	h[":query"] = query.Encode()
	return json.Marshal(obj)
}
