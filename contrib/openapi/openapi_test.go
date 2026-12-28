package openapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/contrib/openapi"
	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
)

type stubVerifier struct{}

func (stubVerifier) Verify(context.Context, *http.Request) (contract.Principal, error) {
	return contract.Principal{Subject: "u1"}, nil
}

type AuditMeta struct {
	CreatedAt time.Time `json:"created_at"`
}

type Address struct {
	City string `json:"city"`
	Zip  string `json:"zip,omitempty"`
}

type TreeNode struct {
	Label    string     `json:"label"`
	Parent   *TreeNode  `json:"parent,omitempty"`
	Children []TreeNode `json:"children,omitempty"`
}

type CreateOrderReq struct {
	TenantID string   `header:"X-Tenant-Id" validate:"required"`
	DryRun   bool     `query:"dry_run"`
	Address  *Address `json:"address"`
	Payload  []byte   `json:"payload"`
	Note     *string  `json:"note,omitempty"`
	Internal string   `json:"-"`
}

type OrderResp struct {
	AuditMeta
	ID      string   `json:"id"`
	Address Address  `json:"address"`
	Tree    TreeNode `json:"tree"`
}

func TestNewHandler_Validation(t *testing.T) {
	if _, err := openapi.NewHandler(); err == nil {
		t.Fatal("expected error when WithServer is omitted")
	}
	if _, err := openapi.NewHandler(openapi.WithServer(nil)); err == nil {
		t.Fatal("expected error for nil server")
	}
	srv, err := httpx.New()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openapi.NewHandler(openapi.WithServer(srv), nil); err == nil {
		t.Fatal("expected error for nil option")
	}
	if _, err := openapi.NewHandler(openapi.WithServer(srv), openapi.WithTitle("")); err == nil {
		t.Fatal("expected error for empty title")
	}
	if _, err := openapi.NewHandler(openapi.WithServer(srv), openapi.WithVersion("")); err == nil {
		t.Fatal("expected error for empty version")
	}
}

func TestHandler_OpenAPI31Contract(t *testing.T) {
	bearer := contract.AuthScheme{Name: "bearerAuth", Type: "http", Scheme: "bearer", Description: "OIDC JWT"}
	apiKey := contract.AuthScheme{Name: "svcKey", Type: "apiKey", In: "header", HeaderName: "X-API-Key"}
	srv, err := httpx.New(
		httpx.WithAuthScheme(bearer, stubVerifier{}),
		httpx.WithAuthScheme(apiKey, stubVerifier{}),
	)
	if err != nil {
		t.Fatal(err)
	}

	httpx.Post(srv, "/orders/{id}", func(_ context.Context, _ CreateOrderReq) (OrderResp, error) {
		return OrderResp{}, nil
	},
		httpx.RequirePerm("order:write"),
		httpx.UseAuthScheme("bearerAuth"),
		httpx.SuccessStatus(http.StatusCreated),
		httpx.Errors(
			contract.ErrorSpec{Status: 409, Code: "DUP_ORDER", Description: "duplicate order"},
			contract.ErrorSpec{Status: 409, Code: "LOCKED", Description: "order locked"},
			contract.ErrorSpec{Status: 422, Code: "BAD_ADDR", Description: "invalid address"},
		),
	)
	httpx.Delete(srv, "/orders/{id}", func(_ context.Context, _ httpx.Empty) (httpx.Empty, error) {
		return httpx.Empty{}, nil
	}, httpx.Public())

	h, err := openapi.NewHandler(
		openapi.WithServer(srv),
		openapi.WithTitle("Orders <API>"),
		openapi.WithVersion("2.0.0"),
		openapi.WithEnvelopeField("data"),
		openapi.WithServerURL("https://api.example.com"),
	)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	// Mutating SpecJSON() copy must not affect served bytes.
	snap := h.SpecJSON()
	snap[0] = 'X'

	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/docs/openapi.json", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("openapi.json status = %d", rr.Code)
	}
	if ct := rr.Header().Get("Content-Type"); !strings.Contains(ct, "application/json") {
		t.Fatalf("unexpected content-type: %q", ct)
	}

	var doc map[string]any
	if err := json.Unmarshal(rr.Body.Bytes(), &doc); err != nil {
		t.Fatalf("invalid json: %v\n%s", err, rr.Body.String())
	}
	if doc["openapi"] != "3.1.0" {
		t.Fatalf("openapi = %v, want 3.1.0", doc["openapi"])
	}

	// Verify components.securitySchemes.
	comps := doc["components"].(map[string]any)
	secSchemes := comps["securitySchemes"].(map[string]any)
	if secSchemes["bearerAuth"] == nil || secSchemes["svcKey"] == nil {
		t.Fatalf("missing securitySchemes: %+v", secSchemes)
	}

	// Verify components.schemas deduplication & special types.
	schemas := comps["schemas"].(map[string]any)
	if schemas["Address"] == nil || schemas["OrderResp"] == nil || schemas["TreeNode"] == nil || schemas["ErrorResponse"] == nil {
		t.Fatalf("missing expected schemas: %v", schemas)
	}
	orderProps := schemas["OrderResp"].(map[string]any)["properties"].(map[string]any)
	// Embedded AuditMeta flattened.
	createdAt, ok := orderProps["created_at"].(map[string]any)
	if !ok || createdAt["format"] != "date-time" {
		t.Fatalf("embedded AuditMeta.created_at missing or wrong: %+v", orderProps["created_at"])
	}
	// Shared Address referenced via $ref.
	addrField := orderProps["address"].(map[string]any)
	if addrField["$ref"] != "#/components/schemas/Address" {
		t.Fatalf("expected $ref to Address, got %+v", addrField)
	}
	// Self-referential TreeNode uses $ref and nullable anyOf.
	treeProps := schemas["TreeNode"].(map[string]any)["properties"].(map[string]any)
	parentField := treeProps["parent"].(map[string]any)
	if _, hasAnyOf := parentField["anyOf"]; !hasAnyOf {
		t.Fatalf("expected nullable anyOf for *TreeNode, got %+v", parentField)
	}

	// Verify POST /orders/{id}.
	paths := doc["paths"].(map[string]any)
	orderPath := paths["/orders/{id}"].(map[string]any)
	post := orderPath["post"].(map[string]any)

	// Security references valid declared scheme.
	sec := post["security"].([]any)
	if len(sec) != 1 || sec[0].(map[string]any)["bearerAuth"] == nil {
		t.Fatalf("unexpected POST security: %+v", sec)
	}

	// Parameters: header + query (no json fields).
	params := post["parameters"].([]any)
	if len(params) != 2 {
		t.Fatalf("expected 2 parameters (header + query), got %d: %+v", len(params), params)
	}

	// Request body schema checks: []byte, nullable *string, nullable *Address, excludes Internal/header/query.
	reqSchema := schemas["CreateOrderReqRequest"].(map[string]any)["properties"].(map[string]any)
	if reqSchema["payload"].(map[string]any)["format"] != "byte" {
		t.Fatalf("expected []byte format=byte, got %+v", reqSchema["payload"])
	}
	noteTypes, ok := reqSchema["note"].(map[string]any)["type"].([]any)
	if !ok || len(noteTypes) != 2 || noteTypes[0] != "string" || noteTypes[1] != "null" {
		t.Fatalf("expected nullable [string, null] for *string, got %+v", reqSchema["note"])
	}
	if _, leaked := reqSchema["Internal"]; leaked {
		t.Fatal("json:\"-\" field must not appear in request schema")
	}
	if _, leaked := reqSchema["X-Tenant-Id"]; leaked {
		t.Fatal("header field must not appear in JSON request body schema")
	}

	// Responses: 201 wrapped in envelope "data", 409 grouped, 422 separate.
	resps := post["responses"].(map[string]any)
	r201 := resps["201"].(map[string]any)
	envSchema := r201["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
	envData := envSchema["properties"].(map[string]any)["data"].(map[string]any)
	if envData["$ref"] != "#/components/schemas/OrderResp" {
		t.Fatalf("expected enveloped $ref to OrderResp, got %+v", envSchema)
	}
	r409Desc := resps["409"].(map[string]any)["description"].(string)
	if !strings.Contains(r409Desc, "DUP_ORDER") || !strings.Contains(r409Desc, "LOCKED") {
		t.Fatalf("expected grouped 409 descriptions, got %q", r409Desc)
	}
	if resps["422"] == nil {
		t.Fatal("expected 422 response")
	}

	// DELETE /orders/{id}: 204 has NO content, Public route has no required security.
	del := orderPath["delete"].(map[string]any)
	del204 := del["responses"].(map[string]any)["204"].(map[string]any)
	if _, hasContent := del204["content"]; hasContent {
		t.Fatalf("204 response must not include content body: %+v", del204)
	}
	if sec, ok := del["security"].([]any); ok && len(sec) != 0 {
		t.Fatalf("public route must not require security, got %+v", sec)
	}

	// HTML docs page escapes title and links spec URL.
	htmlRR := httptest.NewRecorder()
	h.ServeHTTP(htmlRR, httptest.NewRequest(http.MethodGet, "/docs", nil))
	if htmlRR.Code != http.StatusOK || !strings.Contains(htmlRR.Body.String(), "Orders &lt;API&gt;") || !strings.Contains(htmlRR.Body.String(), "/docs/openapi.json") {
		t.Fatalf("unexpected /docs response: code=%d body=%s", htmlRR.Code, htmlRR.Body.String())
	}

	// 404 / 405 handling.
	nf := httptest.NewRecorder()
	h.ServeHTTP(nf, httptest.NewRequest(http.MethodGet, "/docs/nope", nil))
	if nf.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", nf.Code)
	}
	na := httptest.NewRecorder()
	h.ServeHTTP(na, httptest.NewRequest(http.MethodPost, "/docs/openapi.json", nil))
	if na.Code != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405, got %d", na.Code)
	}
}

type Page[T any] struct {
	Items []T `json:"items"`
	Total int `json:"total"`
}

type SharedDTO struct {
	Filter string `query:"filter"`
	Name   string `json:"name"`
}

type intervalSpan string

func TestHandler_GenericRef_SharedDTOSeparation_TypedParamDefaults(t *testing.T) {
	type QueryParams struct {
		Limit   int          `query:"limit" default:"25"`
		Ratio   float64      `query:"ratio" default:"0.5"`
		Enabled bool         `query:"enabled" default:"true"`
		Span    intervalSpan `query:"span" default:"1h"`
	}
	srv, err := httpx.New()
	if err != nil {
		t.Fatal(err)
	}
	httpx.Get(srv, "/items", func(_ context.Context, _ QueryParams) (Page[Address], error) {
		return Page[Address]{}, nil
	}, httpx.Public())
	httpx.Post(srv, "/shared", func(_ context.Context, _ SharedDTO) (SharedDTO, error) {
		return SharedDTO{}, nil
	}, httpx.Public())

	h, err := openapi.NewHandler(openapi.WithServer(srv))
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	var doc map[string]any
	if err := json.Unmarshal(h.SpecJSON(), &doc); err != nil {
		t.Fatal(err)
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)

	// 1. Generic schema key and $ref contain no /, [, or ].
	paths := doc["paths"].(map[string]any)
	getRespSchema := paths["/items"].(map[string]any)["get"].(map[string]any)["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)
	ref := getRespSchema["$ref"].(string)
	if strings.ContainsAny(ref, "[]") || strings.Count(ref, "/") != 3 {
		t.Fatalf("invalid generic $ref JSON Pointer: %q", ref)
	}
	key := strings.TrimPrefix(ref, "#/components/schemas/")
	if schemas[key] == nil {
		t.Fatalf("generic schema %q missing from components.schemas", key)
	}

	// 2. Shared DTO has distinct request and response schemas without collision.
	post := paths["/shared"].(map[string]any)["post"].(map[string]any)
	reqRef := post["requestBody"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"].(string)
	respRef := post["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"].(string)
	if reqRef == respRef {
		t.Fatalf("shared DTO with query tag collided: reqRef=%q respRef=%q", reqRef, respRef)
	}
	reqProps := schemas[strings.TrimPrefix(reqRef, "#/components/schemas/")].(map[string]any)["properties"].(map[string]any)
	respProps := schemas[strings.TrimPrefix(respRef, "#/components/schemas/")].(map[string]any)["properties"].(map[string]any)
	if _, hasFilter := reqProps["Filter"]; hasFilter {
		t.Fatalf("request body schema must exclude query field Filter: %+v", reqProps)
	}
	if _, hasFilter := respProps["Filter"]; !hasFilter {
		t.Fatalf("response schema must retain Filter field: %+v", respProps)
	}

	// 3. Typed parameter defaults & exact type matching (intervalSpan != integer).
	params := paths["/items"].(map[string]any)["get"].(map[string]any)["parameters"].([]any)
	byName := map[string]map[string]any{}
	for _, p := range params {
		pm := p.(map[string]any)
		byName[pm["name"].(string)] = pm["schema"].(map[string]any)
	}
	if byName["limit"]["type"] != "integer" || byName["limit"]["default"] != float64(25) {
		t.Fatalf("limit schema mismatch: %+v", byName["limit"])
	}
	if byName["ratio"]["type"] != "number" || byName["ratio"]["default"] != float64(0.5) {
		t.Fatalf("ratio schema mismatch: %+v", byName["ratio"])
	}
	if byName["enabled"]["type"] != "boolean" || byName["enabled"]["default"] != true {
		t.Fatalf("enabled schema mismatch: %+v", byName["enabled"])
	}
	if byName["span"]["type"] != "string" || byName["span"]["default"] != "1h" {
		t.Fatalf("span (intervalSpan) must be string, not integer: %+v", byName["span"])
	}
}

func TestDescriptionAndDefaultSecurityScheme(t *testing.T) {
	s, err := httpx.New(httpx.WithAuthVerifier(stubVerifier{}))
	if err != nil {
		t.Fatal(err)
	}
	httpx.Get(s, "/ping", func(context.Context, httpx.Empty) (map[string]string, error) {
		return map[string]string{"ok": "1"}, nil
	}, httpx.RequireAuth())
	if err := s.Build(); err != nil {
		t.Fatal(err)
	}
	h, err := openapi.NewHandler(
		openapi.WithServer(s),
		openapi.WithDescription("test desc"),
		openapi.WithDefaultSecurityScheme(contract.AuthScheme{Name: "bearerAuth", Type: "http", Scheme: "bearer"}),
	)
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/docs/openapi.json", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "test desc") || !strings.Contains(rec.Body.String(), "bearerAuth") {
		t.Fatalf("unexpected spec: %d %s", rec.Code, rec.Body.String())
	}
}

func TestEndpointMetadata(t *testing.T) {
	s, _ := httpx.New()
	httpx.Get(s, "/items", func(context.Context, httpx.Empty) (httpx.Empty, error) { return httpx.Empty{}, nil }, httpx.Public(), httpx.WithTags("store"), httpx.WithSummary("List"), httpx.WithEndpointMeta("x-owner", "ops"), httpx.WithEndpointMeta("internal", "hidden"))
	s.Mount("/rpc/", http.NotFoundHandler(), httpx.Public())
	h, err := openapi.NewHandler(openapi.WithServer(s))
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/docs/openapi.json", nil))
	var doc struct {
		Paths map[string]map[string]map[string]any
	}
	if err = json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	op := doc.Paths["/items"]["get"]
	if op["summary"] != "List" || op["tags"].([]any)[0] != "store" || op["x-owner"] != "ops" || op["internal"] != nil || doc.Paths["/rpc/"]["*"] != nil {
		t.Fatalf("paths %+v", doc.Paths)
	}
}

type RecursiveTree map[string]RecursiveTree
type RecursiveList []RecursiveList

func TestRecursiveMapSliceAndExactRequiredToken(t *testing.T) {
	type req struct {
		Tree RecursiveTree `json:"tree"`
		List RecursiveList `json:"list"`
		Must string        `json:"must,omitempty" validate:"omitempty,required"`
	}
	s, err := httpx.New()
	if err != nil {
		t.Fatal(err)
	}
	httpx.Post(s, "/rec", func(context.Context, req) (RecursiveTree, error) {
		return nil, nil
	}, httpx.Public())
	if err := s.Build(); err != nil {
		t.Fatal(err)
	}
	h, err := openapi.NewHandler(openapi.WithServer(s))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(h.SpecJSON(), &doc); err != nil {
		t.Fatal(err)
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	reqSchema := schemas["req"].(map[string]any)
	reqList, _ := reqSchema["required"].([]any)
	var hasMust bool
	for _, r := range reqList {
		if r == "must" {
			hasMust = true
		}
	}
	if !hasMust {
		t.Fatalf("expected must in required fields: %+v", reqList)
	}
	if schemas["RecursiveTree"] == nil || schemas["RecursiveList"] == nil {
		t.Fatalf("missing recursive named schemas: %+v", schemas)
	}
}
