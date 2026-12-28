// Package openapi pre-builds and serves an immutable OpenAPI 3.1.0 document from core/httpx metadata.
// All reflection happens once inside NewHandler; ServeHTTP performs zero reflection and zero allocations beyond response writing.
package openapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"math"
	"net/http"
	"path"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/httpx"
)

const (
	openAPIVersion = "3.1.0"
	defaultTitle   = "API"
	defaultVersion = "1.0.0"
)

// Option configures the OpenAPI Handler.
type Option func(*config) error

type config struct {
	srv             *httpx.Server
	title           string
	version         string
	description     string
	envelopeField   string
	servers         []string
	defaultSecurity *contract.AuthScheme
}

// WithServer sets the httpx.Server whose compiled endpoint metadata is documented.
func WithServer(srv *httpx.Server) Option {
	return func(c *config) error {
		if srv == nil {
			return errors.New("openapi: server must not be nil")
		}
		c.srv = srv
		return nil
	}
}

func WithTitle(title string) Option {
	return func(c *config) error {
		if strings.TrimSpace(title) == "" {
			return errors.New("openapi: title must be non-empty")
		}
		c.title = title
		return nil
	}
}

func WithVersion(version string) Option {
	return func(c *config) error {
		if strings.TrimSpace(version) == "" {
			return errors.New("openapi: version must be non-empty")
		}
		c.version = version
		return nil
	}
}

func WithDescription(desc string) Option {
	return func(c *config) error {
		c.description = desc
		return nil
	}
}

// WithEnvelopeField wraps non-204 typed JSON response schemas under {"<name>": <schema>}.
func WithEnvelopeField(name string) Option {
	return func(c *config) error {
		if strings.TrimSpace(name) == "" {
			return errors.New("openapi: envelope field must be non-empty")
		}
		c.envelopeField = name
		return nil
	}
}

func WithServerURL(u string) Option {
	return func(c *config) error {
		if strings.TrimSpace(u) == "" {
			return errors.New("openapi: server URL must be non-empty")
		}
		c.servers = append(c.servers, u)
		return nil
	}
}

// WithDefaultSecurityScheme sets the fallback security scheme used when the server
// uses an unnamed WithAuthVerifier.
func WithDefaultSecurityScheme(s contract.AuthScheme) Option {
	return func(c *config) error {
		if s.Name == "" || (s.Type != "http" && s.Type != "apiKey") {
			return errors.New("openapi: invalid default security scheme")
		}
		cp := s
		c.defaultSecurity = &cp
		return nil
	}
}

// Handler serves pre-built OpenAPI 3.1.0 JSON at /docs/openapi.json and a minimal HTML page at /docs.
type Handler struct {
	specJSON []byte
	docsHTML []byte
}

// NewHandler compiles the configured httpx.Server's endpoint metadata into immutable OpenAPI 3.1.0 JSON bytes at startup.
func NewHandler(opts ...Option) (*Handler, error) {
	cfg := &config{title: defaultTitle, version: defaultVersion}
	for i, opt := range opts {
		if opt == nil {
			return nil, fmt.Errorf("openapi: option[%d] is nil", i)
		}
		if err := opt(cfg); err != nil {
			return nil, err
		}
	}
	if cfg.srv == nil {
		return nil, errors.New("openapi: WithServer is required")
	}
	doc := buildDocument(cfg.srv, cfg)
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("openapi: marshal spec: %w", err)
	}
	escapedTitle := html.EscapeString(cfg.title)
	page := fmt.Sprintf(`<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><title>%s - API Docs</title></head>
<body>
<h1>%s</h1>
<p>OpenAPI 3.1.0 specification: <a href="/docs/openapi.json">/docs/openapi.json</a></p>
</body>
</html>
`, escapedTitle, escapedTitle)
	return &Handler{specJSON: raw, docsHTML: []byte(page)}, nil
}

// SpecJSON returns a cloned copy of the immutable pre-built OpenAPI JSON document.
func (h *Handler) SpecJSON() []byte { return slices.Clone(h.specJSON) }

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	switch r.URL.Path {
	case "/docs/openapi.json":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(h.specJSON)
		}
	case "/docs", "/docs/":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(h.docsHTML)
		}
	default:
		http.NotFound(w, r)
	}
}

var (
	emptyType    = reflect.TypeFor[httpx.Empty]()
	timeType     = reflect.TypeFor[time.Time]()
	durationType = reflect.TypeFor[time.Duration]()
)

func buildDocument(srv *httpx.Server, cfg *config) map[string]any {
	sb := newSchemaBuilder()
	secSchemes, schemeNames := buildSecuritySchemes(srv.AuthSchemes())
	eps := srv.Endpoints()

	paths := map[string]map[string]any{}
	needDefaultAuth := false

	for _, ep := range eps {
		if ep.Method == "*" {
			continue
		} // Mounted handlers define their own method contracts.
		op := buildOperation(ep, sb, cfg, secSchemes, schemeNames, &needDefaultAuth)
		methodKey := strings.ToLower(ep.Method)
		if paths[ep.Pattern] == nil {
			paths[ep.Pattern] = map[string]any{}
		}
		paths[ep.Pattern][methodKey] = op
	}

	if needDefaultAuth && len(secSchemes) == 0 {
		def := contract.AuthScheme{Name: "bearerAuth", Type: "http", Scheme: "bearer", Description: "Bearer authentication"}
		if cfg.defaultSecurity != nil {
			def = *cfg.defaultSecurity
		}
		secSchemes[def.Name] = authSchemeObj(def)
		// Patch operations that referenced this fallback name if custom.
		if def.Name != "bearerAuth" {
			for _, methods := range paths {
				for _, opAny := range methods {
					op := opAny.(map[string]any)
					if sec, ok := op["security"].([]map[string][]string); ok && len(sec) == 1 {
						if _, has := sec[0]["bearerAuth"]; has {
							op["security"] = []map[string][]string{{def.Name: {}}}
						}
					}
				}
			}
		}
	}

	info := map[string]any{
		"title":   cfg.title,
		"version": cfg.version,
	}
	if cfg.description != "" {
		info["description"] = cfg.description
	}
	components := map[string]any{"schemas": sb.schemas}
	if len(secSchemes) > 0 {
		components["securitySchemes"] = secSchemes
	}
	doc := map[string]any{
		"openapi":    openAPIVersion,
		"info":       info,
		"paths":      paths,
		"components": components,
	}
	if len(cfg.servers) > 0 {
		servers := make([]map[string]any, len(cfg.servers))
		for i, u := range cfg.servers {
			servers[i] = map[string]any{"url": u}
		}
		doc["servers"] = servers
	}
	return doc
}

func buildSecuritySchemes(schemes []contract.AuthScheme) (map[string]map[string]any, []string) {
	out := make(map[string]map[string]any, len(schemes))
	names := make([]string, 0, len(schemes))
	for _, s := range schemes {
		out[s.Name] = authSchemeObj(s)
		names = append(names, s.Name)
	}
	return out, names
}

func authSchemeObj(s contract.AuthScheme) map[string]any {
	obj := map[string]any{"type": s.Type}
	if s.Description != "" {
		obj["description"] = s.Description
	}
	switch s.Type {
	case "http":
		obj["scheme"] = s.Scheme
	case "apiKey":
		obj["in"] = s.In
		obj["name"] = s.HeaderName
	}
	return obj
}

func buildOperation(ep httpx.EndpointMeta, sb *schemaBuilder, cfg *config, secSchemes map[string]map[string]any, schemeNames []string, needDefaultAuth *bool) map[string]any {
	op := map[string]any{}
	if len(ep.Tags) > 0 {
		op["tags"] = ep.Tags
	}
	if ep.Summary != "" {
		op["summary"] = ep.Summary
	}
	for k, v := range ep.Meta {
		if strings.HasPrefix(k, "x-") {
			op[k] = v
		}
	}
	if params := buildParameters(ep.Fields); len(params) > 0 {
		op["parameters"] = params
	}
	if body := buildRequestBody(ep.ReqType, sb); body != nil {
		op["requestBody"] = body
	}
	op["responses"] = buildResponses(ep, sb, cfg.envelopeField)

	switch ep.Policy {
	case contract.PolicyPublic:
		op["security"] = []map[string][]string{}
	case contract.PolicyRequireAuth, contract.PolicyRequirePerm:
		if ep.AuthScheme != "" {
			if _, ok := secSchemes[ep.AuthScheme]; ok {
				op["security"] = []map[string][]string{{ep.AuthScheme: {}}}
			}
		} else if len(schemeNames) > 0 {
			reqs := make([]map[string][]string, len(schemeNames))
			for i, name := range schemeNames {
				reqs[i] = map[string][]string{name: {}}
			}
			op["security"] = reqs
		} else {
			*needDefaultAuth = true
			op["security"] = []map[string][]string{{"bearerAuth": {}}}
		}
	}
	return op
}

func buildParameters(fields []httpx.FieldMeta) []map[string]any {
	var params []map[string]any
	for _, f := range fields {
		if f.Source != "path" && f.Source != "query" && f.Source != "header" {
			continue
		}
		p := map[string]any{
			"name":     f.Name,
			"in":       f.Source,
			"required": f.Required || f.Source == "path",
			"schema":   paramSchemaFromTypeName(f.Type, f.Default),
		}
		params = append(params, p)
	}
	return params
}

func paramSchemaFromTypeName(typeName, def string) map[string]any {
	t := strings.TrimPrefix(typeName, "*")
	switch t {
	case "bool":
		s := map[string]any{"type": "boolean"}
		if def != "" {
			if b, err := strconv.ParseBool(def); err == nil {
				s["default"] = b
			}
		}
		return s
	case "int", "int8", "int16", "int32", "int64":
		s := map[string]any{"type": "integer"}
		if def != "" {
			if n, err := strconv.ParseInt(def, 10, 64); err == nil {
				s["default"] = n
			}
		}
		return s
	case "uint", "uint8", "uint16", "uint32", "uint64", "uintptr":
		s := map[string]any{"type": "integer"}
		if def != "" {
			if n, err := strconv.ParseUint(def, 10, 64); err == nil {
				s["default"] = n
			}
		}
		return s
	case "float32", "float64":
		s := map[string]any{"type": "number"}
		if def != "" {
			if f, err := strconv.ParseFloat(def, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				s["default"] = f
			}
		}
		return s
	case "[]string":
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
	default:
		s := map[string]any{"type": "string"}
		if def != "" {
			s["default"] = def
		}
		return s
	}
}

func buildRequestBody(reqType reflect.Type, sb *schemaBuilder) map[string]any {
	if reqType == nil || reqType == emptyType || reqType.Kind() != reflect.Struct {
		return nil
	}
	if !hasJSONFields(reqType, map[reflect.Type]bool{}) {
		return nil
	}
	schema := sb.structRef(reqType, true)
	return map[string]any{
		"required": true,
		"content": map[string]any{
			"application/json": map[string]any{"schema": schema},
		},
	}
}

func hasJSONFields(t reflect.Type, visiting map[reflect.Type]bool) bool {
	if visiting[t] {
		return false
	}
	visiting[t] = true
	defer delete(visiting, t)
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		if hasNonBodyTag(f.Tag) {
			continue
		}
		jsonTag, hasJSON := f.Tag.Lookup("json")
		if jsonTag == "-" {
			continue
		}
		if f.Anonymous && f.Type.Kind() == reflect.Struct && !hasJSON {
			if hasJSONFields(f.Type, visiting) {
				return true
			}
			continue
		}
		return true
	}
	return false
}

func buildResponses(ep httpx.EndpointMeta, sb *schemaBuilder, envelope string) map[string]any {
	resps := map[string]any{}
	status := ep.SuccessStatus
	if status == 0 {
		if ep.RespType == emptyType {
			status = http.StatusNoContent
		} else {
			status = http.StatusOK
		}
	}
	sk := strconv.Itoa(status)
	if status == http.StatusNoContent || ep.RespType == emptyType || ep.RespType == nil {
		desc := http.StatusText(status)
		if desc == "" {
			desc = "Success"
		}
		resps[sk] = map[string]any{"description": desc}
	} else {
		schema := sb.schemaOf(ep.RespType)
		if envelope != "" {
			schema = map[string]any{
				"type":     "object",
				"required": []string{envelope},
				"properties": map[string]any{
					envelope: schema,
				},
			}
		}
		desc := http.StatusText(status)
		if desc == "" {
			desc = "OK"
		}
		resps[sk] = map[string]any{
			"description": desc,
			"content": map[string]any{
				"application/json": map[string]any{"schema": schema},
			},
		}
	}

	if len(ep.ErrorSpecs) > 0 {
		sb.ensureErrorSchema()
		grouped := map[int][]string{}
		var codes []int
		for _, spec := range ep.ErrorSpecs {
			if _, seen := grouped[spec.Status]; !seen {
				codes = append(codes, spec.Status)
			}
			line := spec.Code
			if spec.Description != "" {
				if line != "" {
					line += ": " + spec.Description
				} else {
					line = spec.Description
				}
			}
			if line != "" {
				grouped[spec.Status] = append(grouped[spec.Status], line)
			}
		}
		slices.Sort(codes)
		for _, code := range codes {
			desc := strings.Join(grouped[code], "; ")
			if desc == "" {
				desc = http.StatusText(code)
			}
			resps[strconv.Itoa(code)] = map[string]any{
				"description": desc,
				"content": map[string]any{
					"application/json": map[string]any{
						"schema": map[string]any{"$ref": "#/components/schemas/ErrorResponse"},
					},
				},
			}
		}
	}
	return resps
}

type schemaKey struct {
	typ     reflect.Type
	reqOnly bool
}

type schemaBuilder struct {
	schemas   map[string]map[string]any
	typeNames map[schemaKey]string
	usedNames map[string]schemaKey
}

func newSchemaBuilder() *schemaBuilder {
	return &schemaBuilder{
		schemas:   map[string]map[string]any{},
		typeNames: map[schemaKey]string{},
		usedNames: map[string]schemaKey{},
	}
}

func (b *schemaBuilder) ensureErrorSchema() {
	if _, exists := b.schemas["ErrorResponse"]; exists {
		return
	}
	b.schemas["ErrorResponse"] = map[string]any{
		"type":     "object",
		"required": []string{"error"},
		"properties": map[string]any{
			"error": map[string]any{
				"type":     "object",
				"required": []string{"code", "message"},
				"properties": map[string]any{
					"code":       map[string]any{"type": "string"},
					"message":    map[string]any{"type": "string"},
					"hint":       map[string]any{"type": "string"},
					"request_id": map[string]any{"type": "string"},
					"trace_id":   map[string]any{"type": "string"},
					"fields": map[string]any{
						"type": "array",
						"items": map[string]any{
							"type":     "object",
							"required": []string{"field", "rule", "message"},
							"properties": map[string]any{
								"field":   map[string]any{"type": "string"},
								"rule":    map[string]any{"type": "string"},
								"message": map[string]any{"type": "string"},
							},
						},
					},
				},
			},
		},
	}
}

func (b *schemaBuilder) schemaName(key schemaKey) string {
	if name, ok := b.typeNames[key]; ok {
		return name
	}
	base := sanitizeName(key.typ.Name())
	if base == "" {
		base = "Anonymous"
	}
	if key.reqOnly {
		base += "Request"
	}
	name := base
	if prev, taken := b.usedNames[name]; taken && prev != key {
		if pkg := path.Base(key.typ.PkgPath()); pkg != "" && pkg != "." {
			name = sanitizeName(pkg) + "_" + base
		}
		for i := 2; ; i++ {
			if prev2, taken2 := b.usedNames[name]; !taken2 || prev2 == key {
				break
			}
			name = fmt.Sprintf("%s_%d", base, i)
		}
	}
	b.typeNames[key] = name
	b.usedNames[name] = key
	return name
}

func sanitizeName(s string) string {
	return strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			return r
		}
		return '_'
	}, s)
}

func (b *schemaBuilder) schemaOf(t reflect.Type) map[string]any {
	if t == nil {
		return map[string]any{}
	}
	if t == timeType {
		return map[string]any{"type": "string", "format": "date-time"}
	}
	if t == durationType {
		return map[string]any{"type": "string", "description": "duration"}
	}
	if t.Kind() == reflect.Pointer {
		inner := b.schemaOf(t.Elem())
		return makeNullable(inner)
	}
	switch t.Kind() {
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	case reflect.Slice, reflect.Array:
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			return map[string]any{"type": "string", "format": "byte"}
		}
		if t.Kind() == reflect.Slice && t.Name() != "" {
			return b.typeRef(t, false, "array", func() map[string]any {
				return map[string]any{"type": "array", "items": b.schemaOf(t.Elem())}
			})
		}
		return map[string]any{"type": "array", "items": b.schemaOf(t.Elem())}
	case reflect.Map:
		if t.Key().Kind() == reflect.String {
			if t.Name() != "" {
				return b.typeRef(t, false, "object", func() map[string]any {
					return map[string]any{"type": "object", "additionalProperties": b.schemaOf(t.Elem())}
				})
			}
			return map[string]any{"type": "object", "additionalProperties": b.schemaOf(t.Elem())}
		}
		return map[string]any{"type": "object"}
	case reflect.Struct:
		if t.Name() != "" {
			return b.structRef(t, false)
		}
		return b.buildStructObject(t, false)
	default:
		return map[string]any{}
	}
}

func makeNullable(s map[string]any) map[string]any {
	if _, hasRef := s["$ref"]; hasRef {
		return map[string]any{"anyOf": []any{s, map[string]any{"type": "null"}}}
	}
	if ts, ok := s["type"].(string); ok {
		cp := make(map[string]any, len(s))
		for k, v := range s {
			cp[k] = v
		}
		cp["type"] = []string{ts, "null"}
		return cp
	}
	return map[string]any{"anyOf": []any{s, map[string]any{"type": "null"}}}
}

func (b *schemaBuilder) structRef(t reflect.Type, filterReqTags bool) map[string]any {
	reqOnly := filterReqTags && hasAnyNonBodyTag(t, map[reflect.Type]bool{})
	return b.typeRef(t, reqOnly, "object", func() map[string]any {
		return b.buildStructObject(t, filterReqTags)
	})
}

func (b *schemaBuilder) typeRef(t reflect.Type, reqOnly bool, placeholderType string, build func() map[string]any) map[string]any {
	key := schemaKey{typ: t, reqOnly: reqOnly}
	name := b.schemaName(key)
	if _, exists := b.schemas[name]; !exists {
		// Pre-register placeholder to break self-referential cycles.
		b.schemas[name] = map[string]any{"type": placeholderType}
		b.schemas[name] = build()
	}
	return map[string]any{"$ref": "#/components/schemas/" + name}
}

func hasAnyNonBodyTag(t reflect.Type, visiting map[reflect.Type]bool) bool {
	if visiting[t] {
		return false
	}
	visiting[t] = true
	defer delete(visiting, t)
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		if hasNonBodyTag(f.Tag) {
			return true
		}
		if _, hasJSON := f.Tag.Lookup("json"); f.Anonymous && f.Type.Kind() == reflect.Struct && !hasJSON {
			if hasAnyNonBodyTag(f.Type, visiting) {
				return true
			}
		}
	}
	return false
}

func (b *schemaBuilder) buildStructObject(t reflect.Type, filterReqTags bool) map[string]any {
	props := map[string]any{}
	var required []string
	b.collectFields(t, filterReqTags, props, &required, map[reflect.Type]bool{})
	obj := map[string]any{
		"type":       "object",
		"properties": props,
	}
	if len(required) > 0 {
		slices.Sort(required)
		obj["required"] = slices.Compact(required)
	}
	return obj
}

func (b *schemaBuilder) collectFields(t reflect.Type, filterReqTags bool, props map[string]any, required *[]string, visiting map[reflect.Type]bool) {
	if visiting[t] {
		return
	}
	visiting[t] = true
	defer delete(visiting, t)
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		if filterReqTags && hasNonBodyTag(f.Tag) {
			continue
		}
		jsonTag, hasJSON := f.Tag.Lookup("json")
		if jsonTag == "-" {
			continue
		}
		if f.Anonymous && f.Type.Kind() == reflect.Struct && !hasJSON {
			b.collectFields(f.Type, filterReqTags, props, required, visiting)
			continue
		}
		name, opts, _ := strings.Cut(jsonTag, ",")
		if name == "" {
			name = f.Name
		}
		props[name] = b.schemaOf(f.Type)
		hasOmitempty := strings.Contains(opts, "omitempty") || strings.Contains(opts, "omitzero")
		valRequired := slices.Contains(strings.Split(f.Tag.Get("validate"), ","), "required")
		if valRequired || (!hasOmitempty && f.Type.Kind() != reflect.Pointer) {
			*required = append(*required, name)
		}
	}
}

func hasNonBodyTag(tag reflect.StructTag) bool {
	if _, ok := tag.Lookup("path"); ok {
		return true
	}
	if _, ok := tag.Lookup("query"); ok {
		return true
	}
	if _, ok := tag.Lookup("header"); ok {
		return true
	}
	return false
}
