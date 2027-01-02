package contract

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
)

// CheckResponse checks a smoke result against the most specific operation,
// resolving only the same local schema references supported by delta.
func (s *Snapshot) CheckResponse(method, path string, status int, mediaType string, body []byte) error {
	if path == "" {
		path = "/"
	}
	segments := strings.Split(path, "/")
	best, ambiguous := -1, false
	var op Operation
	for pattern, methods := range s.Ops {
		candidate, ok := methods[method]
		if !ok {
			continue
		}
		score, matched := matchRoutePattern(pattern, segments)
		if !matched {
			continue
		}
		if score >= best {
			op, ambiguous, best = candidate, score == best, score
		}
	}
	if best < 0 || ambiguous {
		return fmt.Errorf("no unique operation for %s %s", method, path)
	}
	resolver := schemaResolver{maxDepth: 32}
	if err := decodeObject(s.Raw, &resolver.doc); err != nil {
		return err
	}
	var res response
	code := strconv.Itoa(status)
	for _, key := range []string{code, code[:1] + "XX", "default"} {
		if raw, ok := op.Responses[key]; ok {
			resolved, err := resolver.resolveRawRef(raw, "#/components/responses/")
			if err != nil {
				return fmt.Errorf("invalid response %d: %w", status, err)
			}
			if err := json.Unmarshal(resolved, &res); err != nil {
				return fmt.Errorf("invalid response %d: %w", status, err)
			}
			return s.checkBody(method, mediaType, body, res, &resolver)
		}
	}
	return fmt.Errorf("undeclared response status %d", status)
}

func matchRoutePattern(pattern string, segments []string) (int, bool) {
	parts := strings.Split(pattern, "/")
	catchAll := len(parts) > 0 &&
		strings.HasPrefix(parts[len(parts)-1], "{") &&
		strings.HasSuffix(parts[len(parts)-1], "...}")
	if catchAll {
		if len(segments) < len(parts) {
			return 0, false
		}
		parts = parts[:len(parts)-1]
	} else if len(parts) != len(segments) {
		return 0, false
	}
	literals := 0
	for i, p := range parts {
		if strings.HasPrefix(p, "{") && strings.HasSuffix(p, "}") {
			if segments[i] == "" {
				return 0, false
			}
			continue
		}
		if p != segments[i] {
			return 0, false
		}
		literals++
	}
	exactBonus := 1
	if catchAll {
		exactBonus = 0
	}
	return literals*2 + exactBonus, true
}

func (s *Snapshot) checkBody(method, mediaType string, body []byte, res response, resolver *schemaResolver) error {
	if method == "HEAD" || len(res.Content) == 0 {
		return nil
	}
	content, ok := res.Content[mediaType]
	if !ok {
		return fmt.Errorf("undeclared response type %q", mediaType)
	}
	if mediaType != "application/json" && !strings.HasSuffix(mediaType, "+json") {
		return nil
	}
	schema, _, err := resolver.resolve(content.Schema)
	if err != nil {
		return err
	}
	var result any
	if err = json.Unmarshal(body, &result); err != nil {
		return fmt.Errorf("response JSON: %w", err)
	}
	if !matchesType(schema, result) {
		return errors.New("unexpected top-level JSON type")
	}
	m := obj(result)
	if m == nil {
		return nil
	}
	for _, field := range elements(schema["required"]) {
		if _, ok := m[fmt.Sprint(field)]; !ok {
			return fmt.Errorf("missing required field %v", field)
		}
	}
	properties := obj(schema["properties"])
	for k, v := range m {
		if field, ok := properties[k]; ok {
			node, _, err := resolver.flatten(obj(field), 1)
			if err != nil || !matchesType(node, v) {
				return fmt.Errorf("invalid type for field %q", k)
			}
		} else if schema["additionalProperties"] == false {
			return fmt.Errorf("unexpected field %q", k)
		}
	}
	return nil
}

func matchesType(schema object, v any) bool {
	if v == nil && schema["nullable"] == true {
		return true
	}
	kind := "null"
	switch v.(type) {
	case object:
		kind = "object"
	case []any:
		kind = "array"
	case string:
		kind = "string"
	case bool:
		kind = "boolean"
	case float64:
		kind = "number"
	}
	matches := func(t any) bool {
		if t == "integer" && kind == "number" {
			return math.Trunc(v.(float64)) == v.(float64)
		}
		return t == kind
	}
	typ := schema["type"]
	return typ == nil || matches(typ) || slices.ContainsFunc(elements(typ), matches)
}
