package core

import (
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"
)

// deriveSchema 从 Go 类型推导 OpenAPI 3.1 兼容的 JSON Schema map。
// 启动期执行一次；cycle 用 seen 集合打断。
func deriveSchema(t reflect.Type, seen map[reflect.Type]bool) map[string]any {
	if t == nil {
		return map[string]any{}
	}
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	emptyT := reflect.TypeOf(Empty{})
	if t == emptyT {
		return map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}
	}
	if seen[t] {
		return map[string]any{"type": "object", "description": "(recursive reference)"}
	}
	seen[t] = true
	defer delete(seen, t)

	switch t.Kind() {
	case reflect.Struct:
		if t == reflect.TypeOf(time.Time{}) {
			return map[string]any{"type": "string", "format": "date-time"}
		}
		props := map[string]any{}
		var required []string
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			name := strings.Split(f.Tag.Get("json"), ",")[0]
			if name == "" || name == "-" {
				continue
			}
			s := deriveSchema(f.Type, seen)
			decorateSchema(f.Tag.Get("validate"), s)
			props[name] = s
			if rules, err := parseValidateRules(f.Tag.Get("validate")); err == nil && rules.required {
				required = append(required, name)
			}
		}
		schema := map[string]any{"type": "object", "properties": props}
		if len(required) > 0 {
			schema["required"] = required
		}
		return schema
	case reflect.Slice, reflect.Array:
		return map[string]any{"type": "array", "items": deriveSchema(t.Elem(), seen)}
	case reflect.Map:
		return map[string]any{"type": "object", "additionalProperties": deriveSchema(t.Elem(), seen)}
	case reflect.String:
		return map[string]any{"type": "string"}
	case reflect.Bool:
		return map[string]any{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return map[string]any{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return map[string]any{"type": "number"}
	default:
		// interface（含 any）没有静态元素类型，空 Schema 允许任意 JSON 值。
		return map[string]any{}
	}
}

// decorateSchema 把 validate 规则映射为 JSON Schema 关键字。
func decorateSchema(validateTag string, s map[string]any) {
	rules, err := parseValidateRules(validateTag)
	if err != nil {
		return
	}
	kind, _ := s["type"].(string)
	switch kind {
	case "string":
		if rules.min != nil {
			s["minLength"] = int(*rules.min)
		}
		if rules.max != nil {
			s["maxLength"] = int(*rules.max)
		}
	case "integer", "number":
		if rules.min != nil {
			s["minimum"] = *rules.min
		}
		if rules.max != nil {
			s["maximum"] = *rules.max
		}
	case "array":
		if rules.min != nil {
			s["minItems"] = int(*rules.min)
		}
		if rules.max != nil {
			s["maxItems"] = int(*rules.max)
		}
	}
	if len(rules.oneOf) > 0 {
		s["enum"] = rules.oneOf
	}
	switch rules.format {
	case "uuid":
		s["format"] = "uuid"
	case "email":
		s["format"] = "email"
	case "url":
		s["format"] = "uri"
	case "datetime":
		s["format"] = "date-time"
	}
}

// SecurityScheme 是应用显式声明的安全方案：文档只描述装配方真实使用的凭证来源，
// 绝不从 AuthPolicy 猜测类型（docs/roadmap-2027.md 决策 2-B）。
type SecurityScheme struct {
	Name         string // components.securitySchemes 键名，同时用于 security 要求对象
	Type         string // apiKey | http | oauth2 | openIdConnect
	Description  string // 可选；写明真实凭证位置
	In           string // apiKey 必填：header | query | cookie
	ParamName    string // apiKey 必填：携带凭证的参数名（通常是请求头名）
	Scheme       string // http 必填：basic | bearer | digest 等
	BearerFormat string // http 可选：如 JWT
}

// validateSecuritySchemes 在装配期拒绝非法定义：坏方案让 NewApp 直接失败，
// 而不是等 /docs/openapi.json 请求时才暴露。
func validateSecuritySchemes(schemes []SecurityScheme) error {
	seen := map[string]bool{}
	for _, s := range schemes {
		if s.Name == "" {
			return fmt.Errorf("core: security scheme requires a name")
		}
		if seen[s.Name] {
			return fmt.Errorf("core: duplicate security scheme name %q", s.Name)
		}
		seen[s.Name] = true
		switch s.Type {
		case "apiKey":
			switch s.In {
			case "header", "query", "cookie":
			default:
				return fmt.Errorf("core: security scheme %q: apiKey requires In of header, query or cookie", s.Name)
			}
			if s.ParamName == "" {
				return fmt.Errorf("core: security scheme %q: apiKey requires ParamName", s.Name)
			}
		case "http":
			if s.Scheme == "" {
				return fmt.Errorf("core: security scheme %q: http requires Scheme", s.Name)
			}
		case "oauth2", "openIdConnect":
			// 合法类型；文档层不输出额外字段
		default:
			return fmt.Errorf("core: security scheme %q: unsupported type %q (apiKey, http, oauth2, openIdConnect)", s.Name, s.Type)
		}
	}
	return nil
}

// openAPIDocument 汇总全部端点为 OpenAPI 3.1 文档（/docs/openapi.json 输出）。
func openAPIDocument(eps []*endpoint, schemes []SecurityScheme, title, version, addr string) (map[string]any, error) {
	paths := map[string]any{}
	for _, e := range eps {
		path, method := e.meta.Pattern, strings.ToLower(e.meta.Method)
		op := map[string]any{}
		if e.meta.Summary != "" {
			op["summary"] = e.meta.Summary
		}
		if e.meta.Description != "" {
			op["description"] = e.meta.Description
		}
		if e.meta.Deprecated != "" {
			op["deprecated"] = true
			op["description"] = e.meta.Deprecated
		}
		if len(e.meta.Tags) > 0 {
			op["tags"] = e.meta.Tags
		}
		op["operationId"] = fmt.Sprintf("%s_%s", method, strings.NewReplacer("/", "_", "{", "", "}", "", "-", "_").Replace(path))
		switch e.meta.AuthPolicy {
		case "public":
			op["security"] = []any{}
		default:
			// 命名方案已在路由注册时和实际校验器绑定。旧接口只允许唯一可推断的方案。
			name := e.authScheme
			if name == "" {
				switch len(schemes) {
				case 0:
					return nil, fmt.Errorf("openapi: protected endpoint %s %s has no declared security scheme (declare via core.WithSecuritySchemes)", e.meta.Method, e.meta.Pattern)
				case 1:
					name = schemes[0].Name
				default:
					return nil, fmt.Errorf("openapi: %d security schemes declared; cannot decide which one protects %s %s", len(schemes), e.meta.Method, e.meta.Pattern)
				}
			}
			req := []any{}
			if e.meta.AuthPolicy == PolicyRequirePerm.String() {
				for _, p := range e.meta.RequiredPerms {
					req = append(req, p)
				}
			}
			op["security"] = []any{map[string]any{name: req}}
		}
		if e.plan != nil && e.plan.reqSchema != nil {
			if props, ok := e.plan.reqSchema["properties"].(map[string]any); ok && len(props) > 0 {
				op["requestBody"] = map[string]any{
					"required": true,
					"content":  map[string]any{"application/json": map[string]any{"schema": e.plan.reqSchema}},
				}
			}
		}
		if e.plan != nil {
			// path/query/header 绑定字段输出为 OpenAPI parameters（docs/design/01 §schema）。
			var params []any
			for _, s := range e.plan.steps {
				var in string
				switch s.source {
				case srcPath:
					in = "path"
				case srcQuery:
					in = "query"
				case srcHeader:
					in = "header"
				default:
					continue // JSON/default 字段属于 requestBody
				}
				params = append(params, map[string]any{
					"name":     s.name,
					"in":       in,
					"required": s.required || in == "path",
					"schema":   deriveSchema(s.typ, map[reflect.Type]bool{}),
				})
			}
			if len(params) > 0 {
				op["parameters"] = params
			}
		}
		respSchema := map[string]any{}
		if e.plan != nil && e.plan.respSchema != nil {
			respSchema = e.plan.respSchema
		}
		responses := map[string]any{
			fmt.Sprintf("%d", e.meta.SuccessStatus): map[string]any{
				"description": defaultStatusDescription(e.meta.SuccessStatus),
				"content":     map[string]any{"application/json": map[string]any{"schema": respSchema}},
			},
		}
		if len(e.meta.DeclaredErrors) > 0 {
			responses["400"] = map[string]any{"description": "declared errors: " + strings.Join(e.meta.DeclaredErrors, ", ")}
		}
		op["responses"] = responses
		pathItem, _ := paths[path].(map[string]any)
		if pathItem == nil {
			pathItem = map[string]any{}
			paths[path] = pathItem
		}
		pathItem[method] = op
	}
	doc := map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title":       title,
			"version":     version,
			"description": fmt.Sprintf("gGo service %s — generated from route registrations.", addr),
		},
		"paths": paths,
	}
	if len(schemes) > 0 {
		ss := map[string]any{}
		for _, s := range schemes {
			entry := map[string]any{"type": s.Type}
			if s.Description != "" {
				entry["description"] = s.Description
			}
			switch s.Type {
			case "apiKey":
				entry["name"] = s.ParamName
				entry["in"] = s.In
			case "http":
				entry["scheme"] = s.Scheme
				if s.BearerFormat != "" {
					entry["bearerFormat"] = s.BearerFormat
				}
			}
			ss[s.Name] = entry
		}
		doc["components"] = map[string]any{"securitySchemes": ss}
	}
	return doc, nil
}

// deriveSchema 只生成两种可变容器，递归复制以隔离 Endpoints 的调用者。
func cloneSchema(src map[string]any) map[string]any {
	dst := maps.Clone(src)
	for key, v := range dst {
		switch x := v.(type) {
		case map[string]any:
			dst[key] = cloneSchema(x)
		case []string:
			dst[key] = slices.Clone(x)
		}
	}
	return dst
}

func defaultStatusDescription(code int) string {
	switch code {
	case 200:
		return "OK"
	case 201:
		return "Created"
	case 204:
		return "No Content"
	default:
		return fmt.Sprintf("Status %d", code)
	}
}
