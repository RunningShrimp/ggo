package runtimemcp

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/RunningShrimp/ggo/core/httpx"
)

// A root field's source and wire name come from the existing HTTP bind plan.
// Only the startup compiler inspects Go types. It also builds local $defs so
// recursive request types don't require external schema resolution.
func compileInput(ep httpx.EndpointMeta) (inputPlan, json.RawMessage, error) {
	b := builder{defs: map[string]schema{}, refs: map[reflect.Type]string{}}
	plan := inputPlan{}
	for _, f := range ep.Fields {
		if f.Source == "header" {
			continue
		}
		if _, exists := plan[f.Name]; exists {
			return nil, nil, fmt.Errorf("ambiguous field %q", f.Name)
		}
		plan[f.Name] = binding{source: f.Source}
	}
	obj := b.object(ep.ReqType, plan)
	if len(b.defs) > 0 {
		obj["$defs"] = b.defs
	}
	raw, err := json.Marshal(obj)
	return plan, raw, err
}

type schema map[string]any
type builder struct {
	refs map[reflect.Type]string
	defs map[string]schema
}

func (b *builder) object(t reflect.Type, plan inputPlan) schema {
	props := map[string]schema{}
	var required []string
	var collect func(reflect.Type)
	collect = func(t reflect.Type) {
		for f := range t.Fields() {
			if !f.IsExported() {
				continue
			}
			tag, explicit := f.Tag.Lookup("json")
			name, opts, _ := strings.Cut(tag, ",")
			if name == "" {
				name = f.Name
			}
			if plan != nil {
				if f.Tag.Get("header") != "" {
					continue
				}
				if path := f.Tag.Get("path"); path != "" {
					name = path
				} else if query := f.Tag.Get("query"); query != "" {
					name = query
				} else if tag == "-" {
					continue
				}
			} else if tag == "-" {
				continue
			}
			if f.Anonymous && f.Type.Kind() == reflect.Struct && !explicit && f.Tag.Get("path") == "" && f.Tag.Get("query") == "" {
				collect(f.Type)
				continue
			}
			source := plan[name].source
			if source == "query" && f.Type == reflect.TypeFor[[]string]() {
				plan[name] = binding{source: source, list: true}
			}
			ft := f.Type
			if (source == "query" || source == "path") && ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			props[name] = b.of(ft)
			if source == "path" || slices.Contains(strings.Split(f.Tag.Get("validate"), ","), "required") ||
				(plan == nil || source == "json") && f.Type.Kind() != reflect.Pointer && !strings.Contains(opts, "omitempty") && !strings.Contains(opts, "omitzero") {
				required = append(required, name)
			}
		}
	}
	collect(t)
	obj := schema{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		slices.Sort(required)
		obj["required"] = slices.Compact(required)
	}
	return obj
}

func (b *builder) of(t reflect.Type) schema {
	switch t {
	case reflect.TypeFor[json.RawMessage]():
		return schema{}
	case reflect.TypeFor[time.Time]():
		return schema{"type": "string", "format": "date-time"}
	case reflect.TypeFor[time.Duration]():
		return schema{"type": "string", "description": "duration"}
	}
	if t.Name() != "" && (t.Kind() == reflect.Struct || t.Kind() == reflect.Map || t.Kind() == reflect.Slice) {
		name := b.refs[t]
		if name == "" {
			name = "T" + strconv.Itoa(len(b.refs))
			b.refs[t] = name
			b.defs[name] = b.shape(t)
		}
		return schema{"$ref": "#/$defs/" + name}
	}
	return b.shape(t)
}

func (b *builder) shape(t reflect.Type) schema {
	switch t.Kind() {
	case reflect.Pointer:
		return schema{"anyOf": []schema{b.of(t.Elem()), {"type": "null"}}}
	case reflect.String:
		return schema{"type": "string"}
	case reflect.Bool:
		return schema{"type": "boolean"}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64, reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return schema{"type": "integer"}
	case reflect.Float32, reflect.Float64:
		return schema{"type": "number"}
	case reflect.Struct:
		return b.object(t, nil)
	case reflect.Map:
		return schema{"type": "object", "additionalProperties": b.of(t.Elem())}
	case reflect.Array, reflect.Slice:
		if t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8 {
			return schema{"type": "string", "format": "byte"}
		}
		return schema{"type": "array", "items": b.of(t.Elem())}
	default:
		return schema{}
	}
}
