package contract

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"math/big"
	"slices"
	"strings"
)

const (
	DeltaSchemaTypeChanged         = "schema_type_changed"
	DeltaSchemaConstraintTightened = "schema_constraint_tightened"
	DeltaSchemaEnumChanged         = "schema_enum_changed"
	DeltaSchemaNullabilityChanged  = "schema_nullability_changed"
	DeltaSchemaCompositionChanged  = "schema_composition_changed"
	DeltaContentTypeRemoved        = "content_type_removed"
)

type object = map[string]any
type schemaResolver struct {
	doc      object
	maxDepth int
	steps    int
}
type visitPair struct{ oldRef, newRef string }

func obj(v any) object {
	m, _ := v.(object)
	return m
}
func elements(v any) []any {
	a, _ := v.([]any)
	return a
}

// Only ever called on values from the JSON decoder.
func encoded(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func decodeObject(raw []byte, out any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	return d.Decode(out)
}

func (r *schemaResolver) lookup(ref string) object {
	if !strings.HasPrefix(ref, "#/components/schemas/") && !strings.HasPrefix(ref, "#/$defs/") {
		return nil
	}
	return r.lookupAny(ref)
}

func (r *schemaResolver) lookupAny(ref string) object {
	if !strings.HasPrefix(ref, "#/components/") && !strings.HasPrefix(ref, "#/$defs/") {
		return nil
	}
	n := r.doc
	for part := range strings.SplitSeq(ref[2:], "/") {
		n = obj(n[strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")])
	}
	return n
}

func (r *schemaResolver) resolveComponentMap(ref, prefix string) (object, error) {
	seen := map[string]bool{}
	cur := ref
	for depth := 0; depth <= r.maxDepth; depth++ {
		if !strings.HasPrefix(cur, prefix) {
			return nil, fmt.Errorf("invalid or unsupported reference %q", cur)
		}
		if seen[cur] {
			return nil, fmt.Errorf("cyclic reference %q", cur)
		}
		seen[cur] = true
		target := r.lookupAny(cur)
		if target == nil {
			return nil, fmt.Errorf("unresolved reference %q", cur)
		}
		next, hasRef := target["$ref"].(string)
		if !hasRef {
			return target, nil
		}
		cur = next
	}
	return nil, fmt.Errorf("reference depth exceeds %d for %q", r.maxDepth, ref)
}

func (r *schemaResolver) resolveRawRef(raw json.RawMessage, prefix string) (json.RawMessage, error) {
	var node object
	if err := decodeObject(raw, &node); err != nil {
		return nil, err
	}
	ref, ok := node["$ref"].(string)
	if !ok {
		return raw, nil
	}
	target, err := r.resolveComponentMap(ref, prefix)
	if err != nil {
		return nil, err
	}
	return encoded(target), nil
}

// Validate even newly introduced or removed branches which have no comparison peer.
func (r *schemaResolver) validate(v any) error {
	if m := obj(v); m != nil {
		if ref, exists := m["$ref"]; exists {
			if s, _ := ref.(string); r.lookupAny(s) == nil {
				return fmt.Errorf("unsupported or unresolved $ref %q", s)
			}
		}
		for k, child := range m {
			if k == "properties" {
				for prop := range maps.Values(obj(child)) {
					if err := r.validate(prop); err != nil {
						return err
					}
				}
				continue
			}
			if err := r.validate(child); err != nil {
				return err
			}
		}
		return nil
	}
	for _, child := range elements(v) {
		if err := r.validate(child); err != nil {
			return err
		}
	}
	return nil
}

func (r *schemaResolver) resolve(raw json.RawMessage) (object, string, error) {
	if len(raw) == 0 {
		return object{}, "", nil
	}
	var node object
	if err := decodeObject(raw, &node); err != nil {
		return nil, "", err
	}
	return r.flatten(node, 0)
}

func (r *schemaResolver) flatten(node object, depth int) (object, string, error) {
	r.steps++
	if node == nil || depth > r.maxDepth || r.steps > 100_000 {
		return nil, "", fmt.Errorf("invalid schema or expansion limit exceeded")
	}
	out := maps.Clone(node)
	ref, _ := node["$ref"].(string)
	parts := slices.Clone(elements(node["allOf"]))
	if ref != "" {
		parts = append(parts, r.lookup(ref))
	}
	for _, op := range []string{"anyOf", "oneOf"} {
		branches := elements(node[op])
		for i, v := range branches {
			if len(branches) == 2 && obj(v)["type"] == "null" {
				out["nullable"] = true
				delete(out, op)
				parts = append(parts, branches[1-i])
				break
			}
		}
	}
	delete(out, "allOf")
	delete(out, "$ref")
	for _, part := range parts {
		sub, childRef, err := r.flatten(obj(part), depth+1)
		if err != nil {
			return nil, "", err
		}
		if ref == "" && len(parts) == 1 {
			ref = childRef
		}
		for k, v := range sub {
			switch k {
			case "required":
				out[k] = slices.Concat(elements(out[k]), elements(v))
			case "enum":
				if out[k] != nil {
					allowed := values(out[k], true)
					v = slices.DeleteFunc(slices.Clone(elements(v)), func(item any) bool {
						_, ok := slices.BinarySearch(allowed, string(encoded(item)))
						return !ok
					})
				}
				out[k] = v
			case "properties":
				props := object{}
				maps.Copy(props, obj(out[k]))
				for key, field := range obj(v) {
					if prior, ok := props[key]; ok {
						field = object{"allOf": []any{prior, field}}
					}
					props[key] = field
				}
				out[k] = props
			default:
				if out[k] == nil || stricter(k, out[k], v) {
					out[k] = v
				}
			}
		}
	}
	return out, ref, nil
}

func stricter(k string, a, b any) bool {
	if k == "additionalProperties" {
		return b == false && a != false
	}
	if k == "pattern" {
		return b != nil && !bytes.Equal(encoded(a), encoded(b))
	}
	old, _ := a.(json.Number)
	cur, _ := b.(json.Number)
	if cur == "" {
		return false
	}
	x, ok := new(big.Rat).SetString(string(old))
	y, set := new(big.Rat).SetString(string(cur))
	return set && (!ok || strings.HasPrefix(k, "min") && y.Cmp(x) > 0 || strings.HasPrefix(k, "max") && y.Cmp(x) < 0)
}

func values(v any, enum bool) []string {
	if s, ok := v.(string); ok {
		return []string{s}
	}
	var out []string
	for _, item := range elements(v) {
		if s, ok := item.(string); ok && !enum {
			out = append(out, s)
		} else {
			out = append(out, string(encoded(item)))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func diffSchemaDeep(
	prefix string,
	oldRes, newRes *schemaResolver,
	oRaw, nRaw json.RawMessage,
	reqOnly bool,
	depth int,
	seen map[visitPair]bool,
) ([]DeltaFinding, error) {
	if depth > oldRes.maxDepth {
		return nil, fmt.Errorf("schema depth exceeds %d", oldRes.maxDepth)
	}
	o, or, err := oldRes.resolve(oRaw)
	if err != nil {
		return nil, err
	}
	n, nr, err := newRes.resolve(nRaw)
	if err != nil {
		return nil, err
	}
	var out []DeltaFinding
	add := func(kind, detail string) { out = append(out, DeltaFinding{Kind: kind, Detail: prefix + detail}) }
	// A compatible request accepts at least the old values. A compatible
	// response emits at most the old values, reversing the same comparison.
	from, to := o, n
	if !reqOnly {
		from, to = n, o
	}
	a, b := values(from["type"], false), values(to["type"], false)
	fromNull := from["nullable"] == true || slices.Contains(a, "null")
	toNull := to["nullable"] == true || slices.Contains(b, "null")
	if fromNull && !toNull {
		add(DeltaSchemaNullabilityChanged, " nullability changed")
	}
	pair := visitPair{or, nr}
	if or != "" && nr != "" {
		if seen[pair] {
			return out, nil
		}
		seen[pair] = true
		defer delete(seen, pair)
	}
	if !slices.Equal(missing(a, []string{"null"}), missing(b, []string{"null"})) {
		add(DeltaSchemaTypeChanged, " type changed")
	}
	if to["enum"] != nil &&
		(from["enum"] == nil || len(missing(values(from["enum"], true), values(to["enum"], true))) > 0) {
		add(DeltaSchemaEnumChanged, " enum changed")
	}
	constraints := []string{
		"minLength", "maxLength", "minimum", "maximum", "minItems", "maxItems", "pattern", "additionalProperties",
	}
	for _, k := range constraints {
		if stricter(k, from[k], to[k]) {
			add(DeltaSchemaConstraintTightened, " "+k)
		}
	}
	props, next := obj(o["properties"]), obj(n["properties"])
	for _, k := range missing(values(to["required"], false), values(from["required"], false)) {
		if reqOnly {
			add(DeltaRequiredParamAdded, "."+k+" required")
		} else if next[k] != nil || props[k] == nil {
			add(DeltaSchemaConstraintTightened, "."+k+" no longer required")
		}
	}
	walk := func(path string, x, y any) error {
		findings, err := diffSchemaDeep(path, oldRes, newRes, encoded(x), encoded(y), reqOnly, depth+1, seen)
		out = append(out, findings...)
		return err
	}
	for _, k := range slices.Sorted(maps.Keys(props)) {
		if next[k] == nil {
			if !reqOnly {
				add(DeltaResponseFieldRemoved, "."+k+" removed")
			}
		} else if err = walk(prefix+"."+k, props[k], next[k]); err != nil {
			return nil, err
		}
	}
	if o["items"] != nil {
		if n["items"] == nil {
			if !reqOnly {
				add(DeltaResponseFieldRemoved, "[] removed")
			}
		} else if err = walk(prefix+"[]", o["items"], n["items"]); err != nil {
			return nil, err
		}
	}
	for _, op := range []string{"anyOf", "oneOf"} {
		old, cur := values(o[op], true), values(n[op], true)
		if len(missing(old, cur)) > 0 || !reqOnly && len(old) != len(cur) {
			add(DeltaSchemaCompositionChanged, " "+op+" changed")
		}
		for _, branch := range elements(o[op]) {
			if _, ok := slices.BinarySearch(cur, string(encoded(branch))); ok {
				if err = walk(prefix+"."+op, branch, branch); err != nil {
					return nil, err
				}
			}
		}
	}
	return out, nil
}
