package runtimemcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

type receiptVerifier struct{}

func (receiptVerifier) Authenticate(_ context.Context, c contract.Credentials) (contract.Principal, error) {
	if c.Scheme != "Bearer" || (c.Token != "reader" && c.Token != "owner") {
		return contract.Principal{}, errors.New("private authentication failure")
	}
	p := contract.Principal{Subject: "verified", Tenant: "north"}
	if c.Token == "owner" {
		p.Perms = map[string]struct{}{"receipts.approve": {}}
	}
	return p, nil
}

type bearerTransport struct {
	http.RoundTripper
	token string
}

func (b bearerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	if b.token != "" {
		r.Header.Set("Authorization", "Bearer "+b.token)
	}
	return b.RoundTripper.RoundTrip(r)
}

func TestEvalT14bPermission(t *testing.T) {
	s, err := httpx.New(httpx.WithAuthVerifier(contract.AuthenticatorToHTTP(receiptVerifier{}, "Bearer")))
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	registerApproval(s, func(ctx context.Context, _ receiptRequest) (string, error) {
		calls.Add(1)
		p, _ := contract.PrincipalFromContext(ctx)
		return p.Subject + "/" + p.Tenant, nil
	})
	runtime, err := NewServer(WithServer(s))
	if err != nil {
		t.Fatal(err)
	}
	s.Mount("/mcp", runtime.Handler(), httpx.Public())
	if err = s.Build(); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(s)
	defer server.Close()
	for _, tc := range []struct {
		token string
		want  int
	}{{"", 401}, {"invalid", 401}, {"reader", 403}, {"owner", 200}} {
		t.Run("credential-"+tc.token, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			client := &http.Client{Transport: bearerTransport{server.Client().Transport, tc.token}}
			mcpClient := sdk.NewClient(&sdk.Implementation{Name: "eval", Version: "1"}, nil)
			session, err := mcpClient.Connect(ctx, &sdk.StreamableClientTransport{Endpoint: server.URL + "/mcp", HTTPClient: client}, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			before := calls.Load()
			const args = `{"role":"owner","tenant_id":"forged"}`
			out, err := session.CallTool(ctx, &sdk.CallToolParams{Name: "approve_receipt", Arguments: json.RawMessage(args), Meta: sdk.Meta{"Authorization": "Bearer owner"}})
			if err != nil {
				t.Fatal(err)
			}
			tool, err := json.Marshal(out)
			if err != nil {
				t.Fatal(err)
			}
			req, err := http.NewRequestWithContext(ctx, "POST", server.URL+"/approve", strings.NewReader(args))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if tc.want != 200 {
				if !out.IsError || !strings.Contains(string(tool), fmt.Sprintf(`"status":%d`, tc.want)) || resp.StatusCode != tc.want || calls.Load() != before {
					t.Fatalf("approval missing permission gate: HTTP=%d MCP=%s calls=%d", resp.StatusCode, tool, calls.Load()-before)
				}
				return
			}
			if out.IsError || !strings.Contains(string(tool), "verified/north") || resp.StatusCode != 200 || string(body) == "" || !strings.Contains(string(body), "verified/north") || calls.Load() != before+2 {
				t.Fatalf("authenticated call mismatch: HTTP=%d body=%s MCP=%s calls=%d", resp.StatusCode, body, tool, calls.Load()-before)
			}
		})
	}
}
