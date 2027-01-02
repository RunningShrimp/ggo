// Package openapi pre-builds and serves an immutable OpenAPI 3.1.0 document from core/httpx metadata.
// All reflection happens once inside NewHandler; ServeHTTP performs no reflection.
package openapi

import (
	"cmp"
	"context"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"maps"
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
	openAPIVersion  = "3.1.0"
	defaultTitle    = "API"
	defaultVersion  = "1.0.0"
	defaultBasePath = "/docs"
)

// Option configures the OpenAPI Handler.
type Option func(*config) error

type config struct {
	srv             *httpx.Server
	title           string
	version         string
	description     string
	envelopeField   string
	basePath        string
	servers         []string
	defaultSecurity *contract.AuthScheme
}

// WithServer sets the httpx.Server whose compiled endpoint metadata is documented.
func WithServer(srv *httpx.Server) Option {
	return contract.CheckedOption(srv != nil, "openapi: server must not be nil", func(c *config) { c.srv = srv })
}

// WithTitle sets the OpenAPI info.title value.
func WithTitle(title string) Option {
	ok := strings.TrimSpace(title) != ""
	return contract.CheckedOption(ok, "openapi: title must be non-empty", func(c *config) { c.title = title })
}

// WithVersion sets the OpenAPI info.version value.
func WithVersion(version string) Option {
	ok := strings.TrimSpace(version) != ""
	return contract.CheckedOption(ok, "openapi: version must be non-empty", func(c *config) { c.version = version })
}

// WithDescription sets the OpenAPI info.description value.
func WithDescription(desc string) Option {
	return func(c *config) error {
		c.description = desc
		return nil
	}
}

// WithEnvelopeField wraps non-204 typed JSON response schemas under {"<name>": <schema>}.
func WithEnvelopeField(name string) Option {
	ok := strings.TrimSpace(name) != ""
	return contract.CheckedOption(ok, "openapi: envelope field must be non-empty", func(c *config) {
		c.envelopeField = name
	})
}

// WithServerURL appends an OpenAPI servers entry URL.
func WithServerURL(u string) Option {
	ok := strings.TrimSpace(u) != ""
	return contract.CheckedOption(ok, "openapi: server URL must be non-empty", func(c *config) {
		c.servers = append(c.servers, u)
	})
}

// WithBasePath sets the mount prefix for the HTML docs page and openapi.json (default "/docs").
func WithBasePath(base string) Option {
	return func(c *config) error {
		if base == "" || !strings.HasPrefix(base, "/") || strings.ContainsAny(base, " \t\r\n?#") {
			return fmt.Errorf("openapi: invalid base path %q", base)
		}
		if slices.Contains(strings.Split(base, "/"), "..") {
			return fmt.Errorf("openapi: invalid base path %q", base)
		}
		cleaned := strings.TrimRight(path.Clean(base), "/")
		c.basePath = cleaned
		return nil
	}
}

type schemeCheckVerifier struct{}

// Verify satisfies contract.AuthVerifier for scheme validation.
func (schemeCheckVerifier) Verify(context.Context, *http.Request) (contract.Principal, error) {
	return contract.Principal{}, nil
}

// WithDefaultSecurityScheme sets the fallback security scheme used when the server
// uses an unnamed WithAuthVerifier.
func WithDefaultSecurityScheme(s contract.AuthScheme) Option {
	return func(c *config) error {
		if err := contract.ValidateAuthScheme(s, schemeCheckVerifier{}); err != nil {
			return fmt.Errorf("openapi: invalid default security scheme: %w", err)
		}
		cp := s
		c.defaultSecurity = &cp
		return nil
	}
}

// Handler serves pre-built OpenAPI 3.1.0 JSON and a minimal HTML docs page.
// It supports direct serving at its base path (default "/docs") and http.StripPrefix mounting.
type Handler struct {
	specPath         string
	docsPath         string
	specJSON         []byte
	docsHTML         []byte
	strippedDocsHTML []byte
}

func renderDocsHTML(escapedTitle, specHref string) []byte {
	escapedHref := html.EscapeString(specHref)
	page := fmt.Sprintf(`<!doctype html>
<html lang="en">
<head><meta charset="utf-8"><title>%s - API Docs</title></head>
<body>
<h1>%s</h1>
<p>OpenAPI 3.1.0 specification: <a href="%s">%s</a></p>
</body>
</html>
`, escapedTitle, escapedTitle, escapedHref, escapedHref)
	return []byte(page)
}

// NewHandler compiles endpoint metadata into immutable OpenAPI 3.1.0 JSON bytes at startup.
func NewHandler(opts ...Option) (*Handler, error) {
	cfg := &config{title: defaultTitle, version: defaultVersion, basePath: defaultBasePath}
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
	specPath := cfg.basePath + "/openapi.json"
	docsPath := cfg.basePath
	if docsPath == "" {
		docsPath = "/"
	}
	return &Handler{
		specPath:         specPath,
		docsPath:         docsPath,
		specJSON:         raw,
		docsHTML:         renderDocsHTML(escapedTitle, specPath),
		strippedDocsHTML: renderDocsHTML(escapedTitle, "openapi.json"),
	}, nil
}

// SpecJSON returns a cloned copy of the immutable pre-built OpenAPI JSON document.
func (h *Handler) SpecJSON() []byte { return slices.Clone(h.specJSON) }

// ServeHTTP serves the pre-built OpenAPI JSON document and minimal HTML docs page.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	writeHTML := func(body []byte) {
		hdr := w.Header()
		hdr.Set("Content-Type", "text/html; charset=utf-8")
		hdr.Set("X-Content-Type-Options", "nosniff")
		hdr.Set("X-Frame-Options", "DENY")
		hdr.Set("Content-Security-Policy",
			"default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; frame-ancestors 'none'")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(body)
		}
	}
	switch r.URL.Path {
	case h.specPath, "/openapi.json":
		hdr := w.Header()
		hdr.Set("Content-Type", "application/json; charset=utf-8")
		hdr.Set("X-Content-Type-Options", "nosniff")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodGet {
			_, _ = w.Write(h.specJSON)
		}
	case h.docsPath, h.docsPath + "/", "":
		writeHTML(h.docsHTML)
	case "/":
		writeHTML(h.strippedDocsHTML)
	default:
		http.NotFound(w, r)
	}
}

var (
	emptyType           = reflect.TypeFor[httpx.Empty]()
	timeType            = reflect.TypeFor[time.Time]()
	durationType        = reflect.TypeFor[time.Duration]()
	rawMessageType      = reflect.TypeFor[json.RawMessage]()
	textMarshalerType   = reflect.TypeFor[encoding.TextMarshaler]()
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
	jsonMarshalerType   = reflect.TypeFor[json.Marshaler]()
)

func isTextType(t reflect.Type) bool {
	return t.Implements(textMarshalerType) ||
		reflect.PointerTo(t).Implements(textMarshalerType) ||
		reflect.PointerTo(t).Implements(textUnmarshalerType)
}

func isJSONMarshalerType(t reflect.Type) bool {
	return t.Implements(jsonMarshalerType) || reflect.PointerTo(t).Implements(jsonMarshalerType)
}

func embeddedStructType(f reflect.StructField) (reflect.Type, bool) {
	if !f.Anonymous {
		return nil, false
	}
	if tag, hasJSON := f.Tag.Lookup("json"); hasJSON {
		if name, _, _ := strings.Cut(tag, ","); name != "" {
			return nil, false
		}
	}
	et := f.Type
	seen := map[reflect.Type]bool{}
	for et.Kind() == reflect.Pointer {
		if seen[et] {
			return nil, false
		}
		seen[et] = true
		et = et.Elem()
	}
	if et.Kind() != reflect.Struct || et == timeType || et == durationType ||
		isTextType(et) || isJSONMarshalerType(et) {
		return nil, false
	}
	return et, true
}

func normalizeOpenAPIPath(pattern string) string {
	p := pattern
	if strings.HasSuffix(p, "/{$}") {
		return strings.TrimSuffix(p, "{$}")
	}
	if strings.HasSuffix(p, "...}") {
		if idx := strings.LastIndex(p, "{"); idx >= 0 {
			name := strings.TrimSuffix(p[idx+1:], "...}")
			if name != "" && !strings.Contains(name, "/") {
				return p[:idx+1] + name + "}"
			}
		}
	}
	return p
}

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
		normPath := normalizeOpenAPIPath(ep.Pattern)
		if paths[normPath] == nil {
			paths[normPath] = map[string]any{}
		}
		paths[normPath][methodKey] = op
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

func buildOperation(
	ep httpx.EndpointMeta,
	sb *schemaBuilder,
	cfg *config,
	secSchemes map[string]map[string]any,
	schemeNames []string,
	needDefaultAuth *bool,
) map[string]any {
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
	if params := buildParameters(ep.ReqType, ep.Fields); len(params) > 0 {
		op["parameters"] = params
	}
	if body := buildRequestBody(ep.ReqType, sb); body != nil {
		op["requestBody"] = body
	}
	if errCodes := collectErrorCodes(ep.ErrorSpecs); len(errCodes) > 0 {
		op["x-error-codes"] = errCodes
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

type paramKey struct {
	source string
	name   string
}

func collectParamTypes(reqType reflect.Type) map[paramKey]reflect.Type {
	out := map[paramKey]reflect.Type{}
	if reqType == nil || reqType == emptyType || reqType.Kind() != reflect.Struct {
		return out
	}
	walkParamTypes(reqType, out, map[reflect.Type]bool{})
	return out
}

func walkParamTypes(t reflect.Type, out map[paramKey]reflect.Type, visiting map[reflect.Type]bool) {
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
		if src, name := firstParamTag(f.Tag); src != "" {
			out[paramKey{source: src, name: name}] = f.Type
			continue
		}
		if et, ok := embeddedStructType(f); ok {
			walkParamTypes(et, out, visiting)
		}
	}
}

func buildParameters(reqType reflect.Type, fields []httpx.FieldMeta) []map[string]any {
	paramTypes := collectParamTypes(reqType)
	var params []map[string]any
	for _, f := range fields {
		if f.Source != "path" && f.Source != "query" && f.Source != "header" {
			continue
		}
		ft := paramTypes[paramKey{source: f.Source, name: f.Name}]
		var schema map[string]any
		if ft != nil {
			schema = paramSchemaFromType(ft, f.Default)
		} else {
			schema = paramSchemaFromTypeName(f.Type, f.Default)
		}
		if f.Validate != "" {
			schema = applyValidateConstraints(schema, ft, parsePreDiveValidate(f.Validate))
		}
		p := map[string]any{
			"name":     f.Name,
			"in":       f.Source,
			"required": f.Required || f.Source == "path",
			"schema":   schema,
		}
		params = append(params, p)
	}
	return params
}

func withDefault(s map[string]any, def string) map[string]any {
	if def != "" {
		s["default"] = def
	}
	return s
}

func paramSchemaFromType(t reflect.Type, def string) map[string]any {
	seen := map[reflect.Type]bool{}
	for t.Kind() == reflect.Pointer {
		if seen[t] {
			return map[string]any{"type": "string"}
		}
		seen[t] = true
		t = t.Elem()
	}
	if t == timeType {
		return withDefault(map[string]any{"type": "string", "format": "date-time"}, def)
	}
	if t == durationType {
		return withDefault(map[string]any{"type": "string", "description": "duration"}, def)
	}
	if reflect.PointerTo(t).Implements(textUnmarshalerType) {
		return withDefault(map[string]any{"type": "string"}, def)
	}
	switch t.Kind() {
	case reflect.Bool:
		return primitiveSchema("bool", def)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return primitiveSchema("int64", def)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		return primitiveSchema("uint64", def)
	case reflect.Float32, reflect.Float64:
		return primitiveSchema("float64", def)
	case reflect.Slice:
		if t.Elem().Kind() == reflect.String {
			return map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
		}
	}
	return withDefault(map[string]any{"type": "string"}, def)
}

func primitiveSchema(kind, def string) map[string]any {
	var (
		typ string
		dv  any
		ok  bool
	)
	switch kind {
	case "bool":
		typ = "boolean"
		if def != "" {
			v, err := strconv.ParseBool(def)
			dv, ok = v, err == nil
		}
	case "int", "int8", "int16", "int32", "int64":
		typ = "integer"
		if def != "" {
			v, err := strconv.ParseInt(def, 10, 64)
			dv, ok = v, err == nil
		}
	case "uint", "uint8", "uint16", "uint32", "uint64", "uintptr":
		typ = "integer"
		if def != "" {
			v, err := strconv.ParseUint(def, 10, 64)
			dv, ok = v, err == nil
		}
	case "float32", "float64":
		typ = "number"
		if def != "" {
			v, err := strconv.ParseFloat(def, 64)
			dv, ok = v, err == nil && !math.IsNaN(v) && !math.IsInf(v, 0)
		}
	default:
		return withDefault(map[string]any{"type": "string"}, def)
	}
	s := map[string]any{"type": typ}
	if ok {
		s["default"] = dv
	}
	return s
}

func paramSchemaFromTypeName(typeName, def string) map[string]any {
	t := strings.TrimPrefix(typeName, "*")
	if t == "[]string" {
		return map[string]any{"type": "array", "items": map[string]any{"type": "string"}}
	}
	return primitiveSchema(t, def)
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
		"required": sb.hasRequiredFields(schema),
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
		jsonTag := f.Tag.Get("json")
		if jsonTag == "-" {
			continue
		}
		if et, ok := embeddedStructType(f); ok {
			if hasJSONFields(et, visiting) {
				return true
			}
			continue
		}
		return true
	}
	return false
}

func collectErrorCodes(specs []contract.ErrorSpec) []string {
	var out []string
	for _, spec := range specs {
		if spec.Code != "" {
			out = append(out, spec.Code)
		}
	}
	if len(out) == 0 {
		return nil
	}
	slices.Sort(out)
	return slices.Compact(out)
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
		resps[sk] = map[string]any{"description": cmp.Or(http.StatusText(status), "Success")}
	} else {
		schema := sb.schemaOf(ep.RespType)
		if envelope != "" {
			schema = map[string]any{
				"type":       "object",
				"required":   []string{envelope},
				"properties": map[string]any{envelope: schema},
			}
		}
		resps[sk] = map[string]any{
			"description": cmp.Or(http.StatusText(status), "OK"),
			"content": map[string]any{
				"application/json": map[string]any{"schema": schema},
			},
		}
	}

	if len(ep.ErrorSpecs) > 0 {
		sb.ensureErrorSchema()
		grouped := map[int][]string{}
		groupedCodes := map[int][]string{}
		var codes []int
		for _, spec := range ep.ErrorSpecs {
			if _, seen := grouped[spec.Status]; !seen {
				codes = append(codes, spec.Status)
			}
			if spec.Code != "" {
				groupedCodes[spec.Status] = append(groupedCodes[spec.Status], spec.Code)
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
			desc := cmp.Or(strings.Join(grouped[code], "; "), http.StatusText(code))
			respObj := map[string]any{
				"description": desc,
				"content": map[string]any{
					"application/json": map[string]any{
						"schema": map[string]any{"$ref": "#/components/schemas/ErrorResponse"},
					},
				},
			}
			if sc := groupedCodes[code]; len(sc) > 0 {
				slices.Sort(sc)
				respObj["x-error-codes"] = slices.Compact(sc)
			}
			resps[strconv.Itoa(code)] = respObj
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
		usedNames: map[string]schemaKey{"ErrorResponse": {}},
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

func (b *schemaBuilder) hasRequiredFields(schema map[string]any) bool {
	if ref, ok := schema["$ref"].(string); ok {
		name := strings.TrimPrefix(ref, "#/components/schemas/")
		if target, exists := b.schemas[name]; exists {
			schema = target
		}
	}
	req, ok := schema["required"].([]string)
	return ok && len(req) > 0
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
	if t == rawMessageType {
		return map[string]any{}
	}
	if t.Kind() == reflect.Pointer {
		if t.Name() != "" {
			return b.typeRef(t, false, "object", func() map[string]any {
				return makeNullable(b.schemaOf(t.Elem()))
			})
		}
		return makeNullable(b.schemaOf(t.Elem()))
	}
	if isTextType(t) {
		return map[string]any{"type": "string"}
	}
	if isJSONMarshalerType(t) {
		return map[string]any{}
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
		cp := maps.Clone(s)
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

func (b *schemaBuilder) typeRef(
	t reflect.Type, reqOnly bool, placeholderType string, build func() map[string]any,
) map[string]any {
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
		if et, ok := embeddedStructType(f); ok {
			if hasAnyNonBodyTag(et, visiting) {
				return true
			}
		}
	}
	return false
}

func (b *schemaBuilder) buildStructObject(t reflect.Type, filterReqTags bool) map[string]any {
	props := map[string]any{}
	reqMap := map[string]bool{}
	b.collectFields(t, filterReqTags, props, reqMap, map[reflect.Type]bool{})
	obj := map[string]any{
		"type":       "object",
		"properties": props,
	}
	var required []string
	for name, isReq := range reqMap {
		if isReq {
			required = append(required, name)
		}
	}
	if len(required) > 0 {
		slices.Sort(required)
		obj["required"] = required
	}
	return obj
}

func (b *schemaBuilder) collectFields(
	t reflect.Type, filterReqTags bool, props map[string]any, reqMap map[string]bool, visiting map[reflect.Type]bool,
) {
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
		if et, ok := embeddedStructType(f); ok {
			b.collectFields(et, filterReqTags, props, reqMap, visiting)
		}
	}
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		if filterReqTags && hasNonBodyTag(f.Tag) {
			continue
		}
		jsonTag, _ := f.Tag.Lookup("json")
		if jsonTag == "-" {
			continue
		}
		if _, ok := embeddedStructType(f); ok {
			continue
		}
		name, _, _ := strings.Cut(jsonTag, ",")
		if name == "" {
			name = f.Name
		}
		fieldSchema := b.schemaOf(f.Type)
		pv := parsePreDiveValidate(f.Tag.Get("validate"))
		fieldSchema = applyValidateConstraints(fieldSchema, f.Type, pv)
		props[name] = fieldSchema
		reqMap[name] = pv.required
	}
}

type validateSpec struct {
	required bool
	min      *float64
	max      *float64
	gt       *float64
	gte      *float64
	lt       *float64
	lte      *float64
	oneOf    []string
	format   string
}

func parsePreDiveValidate(tag string) validateSpec {
	var vs validateSpec
	for part := range strings.SplitSeq(tag, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, val, hasVal := strings.Cut(part, "=")
		if key == "dive" {
			break
		}
		switch key {
		case "required":
			if !hasVal {
				vs.required = true
			}
		case "email", "uuid", "url", "datetime":
			if !hasVal {
				vs.format = cmp.Or(map[string]string{"url": "uri", "datetime": "date-time"}[key], key)
			}
		case "min", "max", "gt", "gte", "lt", "lte":
			if !hasVal {
				continue
			}
			f, err := strconv.ParseFloat(val, 64)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				continue
			}
			switch key {
			case "min":
				vs.min = &f
			case "max":
				vs.max = &f
			case "gt":
				vs.gt = &f
			case "gte":
				vs.gte = &f
			case "lt":
				vs.lt = &f
			case "lte":
				vs.lte = &f
			}
		case "oneof":
			if !hasVal || val == "" {
				continue
			}
			parts := strings.Split(val, "|")
			if !slices.Contains(parts, "") {
				vs.oneOf = parts
			}
		}
	}
	return vs
}

func setNonNegInt(target map[string]any, key string, v *float64) {
	if v != nil && *v >= 0 && *v == math.Trunc(*v) {
		target[key] = int64(*v)
	}
}

func applyValidateConstraints(schema map[string]any, ft reflect.Type, vs validateSpec) map[string]any {
	if ft == nil {
		return schema
	}
	base := ft
	isPtr := false
	seen := map[reflect.Type]bool{}
	for base.Kind() == reflect.Pointer {
		if seen[base] {
			return schema
		}
		seen[base] = true
		isPtr = true
		base = base.Elem()
	}
	if base == rawMessageType || isJSONMarshalerType(base) && !isTextType(base) {
		return schema
	}
	isText := base == timeType || base == durationType || isTextType(base)
	kind := base.Kind()
	hasAny := vs.format != "" || len(vs.oneOf) > 0 ||
		vs.min != nil || vs.max != nil || vs.gt != nil || vs.gte != nil || vs.lt != nil || vs.lte != nil
	if !hasAny {
		return schema
	}

	target := schema
	if _, hasRef := schema["$ref"]; hasRef {
		cp := maps.Clone(schema)
		schema, target = cp, cp
	} else if isPtr {
		if ts, ok := schema["type"].([]string); ok && len(ts) == 2 && ts[1] == "null" && len(vs.oneOf) > 0 {
			inner := maps.Clone(schema)
			inner["type"] = ts[0]
			schema = map[string]any{"anyOf": []any{inner, map[string]any{"type": "null"}}}
			target = inner
		}
	}

	switch {
	case isText || kind == reflect.String:
		if vs.format != "" {
			target["format"] = vs.format
		}
		if len(vs.oneOf) > 0 {
			target["enum"] = vs.oneOf
		}
		setNonNegInt(target, "minLength", vs.min)
		setNonNegInt(target, "maxLength", vs.max)
	case kind >= reflect.Int && kind <= reflect.Float64 && kind != reflect.Uintptr:
		if vs.min != nil && vs.gte != nil {
			target["minimum"] = max(*vs.min, *vs.gte)
		} else if vs.min != nil {
			target["minimum"] = *vs.min
		} else if vs.gte != nil {
			target["minimum"] = *vs.gte
		}
		if vs.max != nil && vs.lte != nil {
			target["maximum"] = min(*vs.max, *vs.lte)
		} else if vs.max != nil {
			target["maximum"] = *vs.max
		} else if vs.lte != nil {
			target["maximum"] = *vs.lte
		}
		if vs.gt != nil {
			target["exclusiveMinimum"] = *vs.gt
		}
		if vs.lt != nil {
			target["exclusiveMaximum"] = *vs.lt
		}
	case kind == reflect.Slice || kind == reflect.Array:
		setNonNegInt(target, "minItems", vs.min)
		setNonNegInt(target, "maxItems", vs.max)
	case kind == reflect.Map:
		setNonNegInt(target, "minProperties", vs.min)
		setNonNegInt(target, "maxProperties", vs.max)
	}
	return schema
}

func firstParamTag(tag reflect.StructTag) (string, string) {
	for _, k := range []string{"path", "query", "header"} {
		if v, ok := tag.Lookup(k); ok {
			return k, v
		}
	}
	return "", ""
}

func hasNonBodyTag(tag reflect.StructTag) bool {
	src, _ := firstParamTag(tag)
	return src != ""
}
