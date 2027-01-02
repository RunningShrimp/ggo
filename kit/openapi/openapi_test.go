package openapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
	"github.com/RunningShrimp/ggo/kit/openapi"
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
	TenantID string   `header:"X-Tenant-Id" json:"-" validate:"required"`
	DryRun   bool     `query:"dry_run" json:"-"`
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

	// Parameters: header + query (even when marked json:"-").
	params := post["parameters"].([]any)
	if len(params) != 2 {
		t.Fatalf("expected 2 parameters (header + query), got %d: %+v", len(params), params)
	}
	paramByIn := map[string]string{}
	for _, p := range params {
		pm := p.(map[string]any)
		paramByIn[pm["in"].(string)] = pm["name"].(string)
	}
	if paramByIn["header"] != "X-Tenant-Id" || paramByIn["query"] != "dry_run" {
		t.Fatalf("unexpected parameters on POST /orders/{id}: %+v", params)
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
	if _, leaked := reqSchema["TenantID"]; leaked {
		t.Fatal("header field must not appear in JSON request body schema")
	}
	if _, leaked := reqSchema["DryRun"]; leaked {
		t.Fatal("query field must not appear in JSON request body schema")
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
	Filter string `query:"filter" json:"-"`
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
	if _, hasFilter := respProps["Filter"]; hasFilter {
		t.Fatalf("response schema must exclude json:\"-\" field Filter: %+v", respProps)
	}
	sharedParams, ok := post["parameters"].([]any)
	if !ok || len(sharedParams) != 1 ||
		sharedParams[0].(map[string]any)["name"] != "filter" ||
		sharedParams[0].(map[string]any)["in"] != "query" {
		t.Fatalf("expected query parameter filter on POST /shared, got %+v", post["parameters"])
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

type NodePtr *NodePtr
type MutPtrA *MutPtrB
type MutPtrB *MutPtrA

type TestUUID [16]byte

func (u *TestUUID) UnmarshalText(b []byte) error {
	copy(u[:], b)
	return nil
}

type UserID int64

func TestRecursiveNamedPointersSchemaDriftConstraintsHeadersAndMounting(t *testing.T) {
	type ParamReq struct {
		ID   UserID   `path:"id" validate:"gte=1,lte=1000"`
		Kind string   `query:"kind" validate:"oneof=fast|slow"`
		Mail string   `query:"email" validate:"email"`
		Ref  TestUUID `query:"ref"`
	}
	type BodyOptReq struct {
		Raw  json.RawMessage `json:"raw"`
		ID   TestUUID        `json:"id"`
		Ptr  NodePtr         `json:"ptr"`
		MutA MutPtrA         `json:"mut_a"`
		Note string          `json:"note"`
		Tags []string        `json:"tags" validate:"min=1,max=5,dive,required"`
		Role *string         `json:"role" validate:"oneof=admin|user"`
		Link string          `json:"link" validate:"url"`
		At   string          `json:"at" validate:"datetime"`
		Age  int             `json:"age" validate:"gt=0,lt=150"`
	}
	type BodyReqReq struct {
		Name string `json:"name" validate:"required,min=2,max=50"`
	}

	s, err := httpx.New()
	if err != nil {
		t.Fatal(err)
	}
	httpx.Get(s, "/users/{id}", func(context.Context, ParamReq) (httpx.Empty, error) {
		return httpx.Empty{}, nil
	}, httpx.Public())
	httpx.Post(s, "/opt", func(context.Context, BodyOptReq) (httpx.Empty, error) {
		return httpx.Empty{}, nil
	}, httpx.Public())
	httpx.Post(s, "/req", func(context.Context, BodyReqReq) (httpx.Empty, error) {
		return httpx.Empty{}, nil
	}, httpx.Public())
	if err := s.Build(); err != nil {
		t.Fatal(err)
	}

	// Invalid default security scheme must be rejected via contract.ValidateAuthScheme.
	if _, err := openapi.NewHandler(
		openapi.WithServer(s),
		openapi.WithDefaultSecurityScheme(contract.AuthScheme{Name: "bad name!", Type: "http", Scheme: "bearer"}),
	); err == nil {
		t.Fatal("expected invalid security scheme name rejected")
	}
	if _, err := openapi.NewHandler(
		openapi.WithServer(s),
		openapi.WithDefaultSecurityScheme(contract.AuthScheme{Name: "hdrKey", Type: "apiKey"}),
	); err == nil {
		t.Fatal("expected incomplete apiKey scheme rejected")
	}
	if _, err := openapi.NewHandler(openapi.WithServer(s), openapi.WithBasePath("../bad")); err == nil {
		t.Fatal("expected invalid base path rejected")
	}

	h, err := openapi.NewHandler(openapi.WithServer(s), openapi.WithBasePath("/api/docs"))
	if err != nil {
		t.Fatalf("NewHandler: %v", err)
	}

	var doc map[string]any
	if err := json.Unmarshal(h.SpecJSON(), &doc); err != nil {
		t.Fatal(err)
	}
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	paths := doc["paths"].(map[string]any)

	// Recursive named pointers must terminate with $ref schemas.
	if schemas["NodePtr"] == nil || schemas["MutPtrA"] == nil || schemas["MutPtrB"] == nil {
		t.Fatalf("missing recursive named pointer schemas: %+v", schemas)
	}

	// /opt: requestBody.required must be false (no pre-dive validate:"required" fields).
	optPost := paths["/opt"].(map[string]any)["post"].(map[string]any)
	optBody := optPost["requestBody"].(map[string]any)
	if optBody["required"] != false {
		t.Fatalf("expected optional requestBody.required=false, got %v", optBody["required"])
	}
	optSchema := schemas["BodyOptReq"].(map[string]any)
	if _, hasReq := optSchema["required"]; hasReq {
		t.Fatalf("expected no required JSON fields on BodyOptReq, got %+v", optSchema["required"])
	}
	props := optSchema["properties"].(map[string]any)
	if raw := props["raw"].(map[string]any); len(raw) != 0 {
		t.Fatalf("expected json.RawMessage schema {}, got %+v", raw)
	}
	if id := props["id"].(map[string]any); id["type"] != "string" {
		t.Fatalf("expected TextUnmarshaler [16]byte UUID schema type=string, got %+v", id)
	}
	if tags := props["tags"].(map[string]any); tags["minItems"] != float64(1) || tags["maxItems"] != float64(5) {
		t.Fatalf("expected slice min/max mapped to minItems/maxItems, got %+v", tags)
	}
	if role := props["role"].(map[string]any); role["anyOf"] == nil {
		t.Fatalf("expected nullable oneof encoded as anyOf, got %+v", role)
	}
	if link := props["link"].(map[string]any); link["format"] != "uri" {
		t.Fatalf("expected url mapped to format=uri, got %+v", link)
	}
	if at := props["at"].(map[string]any); at["format"] != "date-time" {
		t.Fatalf("expected datetime mapped to format=date-time, got %+v", at)
	}
	if age := props["age"].(map[string]any); age["exclusiveMinimum"] != float64(0) || age["exclusiveMaximum"] != float64(150) {
		t.Fatalf("expected gt/lt mapped to exclusiveMinimum/exclusiveMaximum, got %+v", age)
	}

	// /req: requestBody.required must be true when a JSON field has validate:"required".
	reqPost := paths["/req"].(map[string]any)["post"].(map[string]any)
	if reqPost["requestBody"].(map[string]any)["required"] != true {
		t.Fatalf("expected requestBody.required=true when required JSON field exists")
	}
	nameProp := schemas["BodyReqReq"].(map[string]any)["properties"].(map[string]any)["name"].(map[string]any)
	if nameProp["minLength"] != float64(2) || nameProp["maxLength"] != float64(50) {
		t.Fatalf("expected string min/max mapped to minLength/maxLength, got %+v", nameProp)
	}

	// Named primitive parameter UserID -> integer with gte/lte constraints; TestUUID -> string.
	params := paths["/users/{id}"].(map[string]any)["get"].(map[string]any)["parameters"].([]any)
	byName := map[string]map[string]any{}
	for _, p := range params {
		pm := p.(map[string]any)
		byName[pm["name"].(string)] = pm["schema"].(map[string]any)
	}
	if byName["id"]["type"] != "integer" || byName["id"]["minimum"] != float64(1) || byName["id"]["maximum"] != float64(1000) {
		t.Fatalf("expected named int64 UserID param schema integer [1,1000], got %+v", byName["id"])
	}
	if byName["ref"]["type"] != "string" {
		t.Fatalf("expected TextUnmarshaler query param string, got %+v", byName["ref"])
	}
	if byName["email"]["format"] != "email" {
		t.Fatalf("expected email format on query param, got %+v", byName["email"])
	}
	if enum, ok := byName["kind"]["enum"].([]any); !ok || len(enum) != 2 {
		t.Fatalf("expected oneof enum on query param, got %+v", byName["kind"])
	}

	// Security headers on /api/docs and sub-path serving (direct + http.StripPrefix).
	htmlRR := httptest.NewRecorder()
	h.ServeHTTP(htmlRR, httptest.NewRequest(http.MethodGet, "/api/docs", nil))
	if htmlRR.Code != http.StatusOK || !strings.Contains(htmlRR.Body.String(), "/api/docs/openapi.json") {
		t.Fatalf("unexpected /api/docs response: %d %s", htmlRR.Code, htmlRR.Body.String())
	}
	if htmlRR.Header().Get("X-Content-Type-Options") != "nosniff" ||
		htmlRR.Header().Get("X-Frame-Options") != "DENY" ||
		htmlRR.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("missing security headers on docs HTML: %+v", htmlRR.Header())
	}

	specRR := httptest.NewRecorder()
	h.ServeHTTP(specRR, httptest.NewRequest(http.MethodGet, "/api/docs/openapi.json", nil))
	if specRR.Code != http.StatusOK || specRR.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("unexpected spec response: %d %+v", specRR.Code, specRR.Header())
	}

	// StripPrefix mounting.
	stripped := http.StripPrefix("/sub/docs", h)
	sHTML := httptest.NewRecorder()
	stripped.ServeHTTP(sHTML, httptest.NewRequest(http.MethodGet, "/sub/docs/", nil))
	if sHTML.Code != http.StatusOK || !strings.Contains(sHTML.Body.String(), `href="openapi.json"`) {
		t.Fatalf("unexpected stripped docs response: %d %s", sHTML.Code, sHTML.Body.String())
	}
	sSpec := httptest.NewRecorder()
	stripped.ServeHTTP(sSpec, httptest.NewRequest(http.MethodGet, "/sub/docs/openapi.json", nil))
	if sSpec.Code != http.StatusOK {
		t.Fatalf("unexpected stripped spec response: %d", sSpec.Code)
	}
}

type ErrorResponse struct {
	Detail string `json:"detail"`
}

type EmbeddedBase struct {
	Name   string `json:"name" validate:"required"`
	Shared string `json:"shared" validate:"required"`
}

type ShadowOuter struct {
	*EmbeddedBase
	Shared int `json:"shared"`
}

type textOnlyVal struct{ raw string }

func (v textOnlyVal) MarshalText() ([]byte, error) { return []byte(v.raw), nil }

type jsonOnlyVal struct{ secret string }

func (v jsonOnlyVal) MarshalJSON() ([]byte, error) { return []byte(`"` + v.secret + `"`), nil }

type MarshalerResp struct {
	Text   textOnlyVal `json:"text"`
	Custom jsonOnlyVal `json:"custom"`
}

func TestPathNormalizationErrorReservationEmbeddedShadowMarshalersAndXErrorCodes(t *testing.T) {
	srv, err := httpx.New()
	if err != nil {
		t.Fatal(err)
	}
	httpx.Get(srv, "/{$}", func(context.Context, httpx.Empty) (ErrorResponse, error) {
		return ErrorResponse{}, nil
	}, httpx.Public(), httpx.Errors(
		contract.ErrorSpec{Status: 400, Code: "BAD_REQ", Description: "bad request"},
		contract.ErrorSpec{Status: 409, Code: "DUP", Description: "dup"},
	))
	httpx.Get(srv, "/items/{$}", func(context.Context, httpx.Empty) (ShadowOuter, error) {
		return ShadowOuter{}, nil
	}, httpx.Public())
	type FileReq struct {
		Path string `path:"path"`
	}
	httpx.Get(srv, "/files/{path...}", func(context.Context, FileReq) (MarshalerResp, error) {
		return MarshalerResp{}, nil
	}, httpx.Public())

	h, err := openapi.NewHandler(openapi.WithServer(srv))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(h.SpecJSON(), &doc); err != nil {
		t.Fatal(err)
	}
	paths := doc["paths"].(map[string]any)
	for _, want := range []string{"/", "/items/", "/files/{path}"} {
		if paths[want] == nil {
			t.Fatalf("missing normalized path %q in %+v", want, paths)
		}
	}
	if paths["/{$}"] != nil || paths["/items/{$}"] != nil || paths["/files/{path...}"] != nil {
		t.Fatalf("unnormalized ServeMux pattern leaked into OpenAPI paths: %+v", paths)
	}

	// x-error-codes emitted on operation and error response.
	rootGet := paths["/"].(map[string]any)["get"].(map[string]any)
	opCodes, ok := rootGet["x-error-codes"].([]any)
	if !ok || len(opCodes) != 2 || opCodes[0] != "BAD_REQ" || opCodes[1] != "DUP" {
		t.Fatalf("unexpected operation x-error-codes: %+v", rootGet["x-error-codes"])
	}
	r400 := rootGet["responses"].(map[string]any)["400"].(map[string]any)
	r400Codes, ok := r400["x-error-codes"].([]any)
	if !ok || len(r400Codes) != 1 || r400Codes[0] != "BAD_REQ" {
		t.Fatalf("unexpected 400 x-error-codes: %+v", r400["x-error-codes"])
	}

	// User ErrorResponse must be disambiguated and not clobber framework ErrorResponse.
	schemas := doc["components"].(map[string]any)["schemas"].(map[string]any)
	fwErr := schemas["ErrorResponse"].(map[string]any)["properties"].(map[string]any)
	if fwErr["error"] == nil {
		t.Fatalf("framework ErrorResponse clobbered: %+v", fwErr)
	}
	r200Ref := rootGet["responses"].(map[string]any)["200"].(map[string]any)["content"].(map[string]any)["application/json"].(map[string]any)["schema"].(map[string]any)["$ref"].(string)
	if r200Ref == "#/components/schemas/ErrorResponse" {
		t.Fatalf("user ErrorResponse collided with framework ErrorResponse: %q", r200Ref)
	}

	// *EmbeddedBase unwrapped and ShadowOuter.Shared shadows EmbeddedBase.Shared (both type and required).
	shadow := schemas["ShadowOuter"].(map[string]any)
	shadowProps := shadow["properties"].(map[string]any)
	if shadowProps["name"] == nil {
		t.Fatalf("embedded *EmbeddedBase.name missing: %+v", shadowProps)
	}
	if shadowProps["shared"].(map[string]any)["type"] != "integer" {
		t.Fatalf("outer Shared did not shadow embedded Shared: %+v", shadowProps["shared"])
	}
	shadowReq, _ := shadow["required"].([]any)
	if len(shadowReq) != 1 || shadowReq[0] != "name" {
		t.Fatalf("expected only name required after shadowing, got %+v", shadowReq)
	}

	// TextMarshaler -> string; json.Marshaler -> {} (not empty object schema).
	marshProps := schemas["MarshalerResp"].(map[string]any)["properties"].(map[string]any)
	if marshProps["text"].(map[string]any)["type"] != "string" {
		t.Fatalf("expected TextMarshaler schema type=string, got %+v", marshProps["text"])
	}
	if custom := marshProps["custom"].(map[string]any); len(custom) != 0 {
		t.Fatalf("expected json.Marshaler schema {}, got %+v", custom)
	}
}
