package runtimemcp

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
)

func (c *config) agentCard(endpoints []httpx.EndpointMeta) (http.Handler, error) {
	if c.card == nil {
		return http.NotFoundHandler(), nil
	}
	u, err := url.Parse(c.card.URL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.Scheme != "http" && u.Scheme != "https" {
		return nil, errors.New("mcp: expected public HTTP(S) agent URL")
	}
	schemes := map[string]contract.AuthScheme{}
	for _, a := range c.srv.AuthSchemes() {
		schemes[a.Name] = a
	}
	security := map[string]any{}
	skills := make([]map[string]any, 0, len(endpoints))
	for _, ep := range endpoints {
		t := ep.MCPTool
		skill := map[string]any{"id": t.Name, "name": t.Name, "description": t.Description, "tags": []string{"mcp"}}
		if ep.Policy != contract.PolicyPublic {
			name := ep.AuthScheme
			a := schemes[name]
			if name == "" {
				name = "bearerAuth"
				a = contract.AuthScheme{Type: "http", Scheme: "bearer"}
			}
			spec := map[string]string{"type": a.Type}
			if a.Type == "apiKey" {
				spec["in"], spec["name"] = a.In, a.HeaderName
			} else {
				spec["scheme"] = a.Scheme
			}
			security[name] = spec
			skill["security"] = []map[string][]string{{name: {}}}
		}
		skills = append(skills, skill)
	}
	data, err := json.Marshal(map[string]any{
		"protocolVersion": "0.3.0", "name": c.name, "description": c.card.Description, "version": c.version, "url": u.String(),
		"capabilities": map[string]bool{"streaming": false}, "defaultInputModes": []string{"application/json"},
		"defaultOutputModes": []string{"application/json"}, "skills": skills, "securitySchemes": security,
	})
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = w.Write(data)
	}), nil
}
