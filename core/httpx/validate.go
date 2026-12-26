package httpx

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/RunningShrimp/ggo/core/contract"
)

// Validator allows request structs to perform custom validation after tag checks.
type Validator interface{ Validate() error }

// ValidatorCtx allows request structs to perform context-aware custom validation.
type ValidatorCtx interface{ ValidateWithContext(context.Context) error }

type ruleSet struct {
	required, omitempty bool
	min, max            *float64
	gt, gte, lt, lte    *float64
	oneOf               []string
	format              string
}

type parsedValidate struct {
	pre, post ruleSet
	dive      bool
}

func parseValidateRules(tag string) (parsedValidate, error) {
	var pv parsedValidate
	cur := &pv.pre
	for part := range strings.SplitSeq(tag, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, val, hasVal := strings.Cut(part, "=")
		switch key {
		case "dive":
			if hasVal || pv.dive {
				return pv, fmt.Errorf("invalid validate rule %q", part)
			}
			pv.dive, cur = true, &pv.post
		case "omitempty", "required", "uuid", "email", "url", "datetime":
			if hasVal {
				return pv, fmt.Errorf("validate rule %q must not have a value", key)
			}
			switch key {
			case "omitempty":
				cur.omitempty = true
			case "required":
				cur.required = true
			default:
				cur.format = key
			}
		case "min", "max", "gt", "gte", "lt", "lte":
			f, err := strconv.ParseFloat(val, 64)
			if !hasVal || err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				return pv, fmt.Errorf("invalid %s rule %q: must be a finite number", key, part)
			}
			slots := map[string]**float64{"min": &cur.min, "max": &cur.max, "gt": &cur.gt, "gte": &cur.gte, "lt": &cur.lt, "lte": &cur.lte}
			*slots[key] = &f
		case "oneof":
			parts := strings.Split(val, "|")
			if !hasVal || val == "" || slices.Contains(parts, "") {
				return pv, fmt.Errorf("invalid validate rule %q", part)
			}
			cur.oneOf = parts
		default:
			return pv, fmt.Errorf("unknown validate rule %q", key)
		}
	}
	return pv, nil
}

type valFn func(field string, v reflect.Value, out *[]contract.FieldViolation)

type valueValidator struct {
	field string
	path  []int
	check valFn
}

func makeFieldValidators(field string, ft reflect.Type, path []int, pv parsedValidate) ([]valueValidator, error) {
	var out []valueValidator
	add := func(fn valFn) { out = append(out, valueValidator{field: field, path: path, check: fn}) }
	if pv.pre.required {
		add(reqCheck)
	}
	if fn, err := buildScalarValidator(ft, pv.pre, field); err != nil {
		return nil, err
	} else if fn != nil {
		add(fn)
	}
	if !pv.dive {
		return out, nil
	}
	if ft.Kind() != reflect.Slice && ft.Kind() != reflect.Array {
		return nil, fmt.Errorf("field %q: dive requires slice or array, got %s", field, ft.Kind())
	}
	elemFn, err := buildElemValidator(ft.Elem(), pv.post, field)
	if err != nil {
		return nil, err
	}
	add(func(f string, v reflect.Value, vs *[]contract.FieldViolation) {
		for i := range v.Len() {
			elemFn(fmt.Sprintf("%s[%d]", f, i), v.Index(i), vs)
		}
	})
	return out, nil
}

func reqCheck(f string, v reflect.Value, vs *[]contract.FieldViolation) {
	if isEmptyValue(v) {
		*vs = append(*vs, contract.FieldViolation{Field: f, Rule: "required", Message: "must not be empty"})
	}
}

func buildElemValidator(et reflect.Type, rules ruleSet, field string) (valFn, error) {
	isPtr := et.Kind() == reflect.Pointer
	base := et
	if isPtr {
		base = et.Elem()
	}
	var nested []valueValidator
	if base.Kind() == reflect.Struct && !reflect.PointerTo(base).Implements(textUnmarshalerType) {
		var err error
		if nested, err = compileStructValidators(base, nil); err != nil {
			return nil, err
		}
	}
	scalar, err := buildScalarValidator(et, rules, field)
	if err != nil {
		return nil, err
	}
	return func(f string, v reflect.Value, vs *[]contract.FieldViolation) {
		if rules.required {
			reqCheck(f, v, vs)
			if isEmptyValue(v) {
				return
			}
		}
		if rules.omitempty && isEmptyValue(v) {
			return
		}
		if scalar != nil {
			scalar(f, v, vs)
		}
		if len(nested) == 0 {
			return
		}
		if isPtr {
			if v.IsNil() {
				return
			}
			v = v.Elem()
		}
		for _, nv := range nested {
			nv.check(f+"."+nv.field, v.FieldByIndex(nv.path), vs)
		}
	}, nil
}

func compileStructValidators(t reflect.Type, prefix []int) ([]valueValidator, error) {
	var vals []valueValidator
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		path := appendIndex(prefix, f.Index)
		if f.Anonymous && f.Type.Kind() == reflect.Struct && f.Tag.Get("json") == "" {
			sub, err := compileStructValidators(f.Type, path)
			if err != nil {
				return nil, err
			}
			vals = append(vals, sub...)
			continue
		}
		name := jsonFieldName(f)
		if name == "-" {
			name = f.Name
		}
		pv, err := parseValidateRules(f.Tag.Get("validate"))
		if err != nil {
			return nil, fmt.Errorf("field %s: %w", name, err)
		}
		fvs, err := makeFieldValidators(name, f.Type, path, pv)
		if err != nil {
			return nil, err
		}
		vals = append(vals, fvs...)
		if err := appendNestedStructValidators(&vals, name, f.Type, path); err != nil {
			return nil, err
		}
	}
	return vals, nil
}

func appendNestedStructValidators(dst *[]valueValidator, name string, ft reflect.Type, path []int) error {
	isPtr := ft.Kind() == reflect.Pointer
	base := ft
	if isPtr {
		base = ft.Elem()
	}
	if base.Kind() != reflect.Struct || reflect.PointerTo(base).Implements(textUnmarshalerType) {
		return nil
	}
	nested, err := compileStructValidators(base, nil)
	if err != nil || len(nested) == 0 {
		return err
	}
	*dst = append(*dst, valueValidator{field: name, path: path, check: func(f string, v reflect.Value, vs *[]contract.FieldViolation) {
		if isPtr {
			if v.IsNil() {
				return
			}
			v = v.Elem()
		}
		for _, nv := range nested {
			nv.check(f+"."+nv.field, v.FieldByIndex(nv.path), vs)
		}
	}})
	return nil
}

func buildScalarValidator(ft reflect.Type, r ruleSet, field string) (valFn, error) {
	isPtr := ft.Kind() == reflect.Pointer
	base := ft
	if isPtr {
		base = ft.Elem()
	}
	kind := base.Kind()
	hasNum := r.gt != nil || r.gte != nil || r.lt != nil || r.lte != nil
	hasLen := r.min != nil || r.max != nil
	isNum := kind >= reflect.Int && kind <= reflect.Float64 && kind != reflect.Uintptr
	if r.format != "" && kind != reflect.String {
		return nil, fmt.Errorf("field %q: rule %q requires string, got %s", field, r.format, ft)
	}
	if hasNum && !isNum {
		return nil, fmt.Errorf("field %q: numeric rule requires numeric type, got %s", field, ft)
	}
	if hasLen && !isNum && kind != reflect.String && kind != reflect.Slice && kind != reflect.Map && kind != reflect.Array {
		return nil, fmt.Errorf("field %q: min/max unsupported for %s", field, ft)
	}
	if len(r.oneOf) > 0 && kind != reflect.String {
		return nil, fmt.Errorf("field %q: oneof requires string, got %s", field, ft)
	}
	if r.format == "" && !hasNum && !hasLen && len(r.oneOf) == 0 {
		return nil, nil
	}
	return func(f string, v reflect.Value, vs *[]contract.FieldViolation) {
		if isPtr {
			if v.IsNil() {
				return
			}
			v = v.Elem()
		}
		if r.omitempty && isEmptyValue(v) {
			return
		}
		switch kind {
		case reflect.String:
			checkString(f, v.String(), r, vs)
		case reflect.Slice, reflect.Map, reflect.Array:
			checkLen(f, v.Len(), r, vs)
		default:
			checkNum(f, floatOf(v), r, vs)
		}
	}, nil
}

func checkLen(f string, l int, r ruleSet, vs *[]contract.FieldViolation) {
	n := float64(l)
	if r.min != nil && n < *r.min {
		*vs = append(*vs, contract.FieldViolation{Field: f, Rule: "min", Message: fmt.Sprintf("min length %g", *r.min)})
	}
	if r.max != nil && n > *r.max {
		*vs = append(*vs, contract.FieldViolation{Field: f, Rule: "max", Message: fmt.Sprintf("max length %g", *r.max)})
	}
}

func checkString(f, s string, r ruleSet, vs *[]contract.FieldViolation) {
	if r.min != nil || r.max != nil {
		checkLen(f, utf8.RuneCountInString(s), r, vs)
	}
	if len(r.oneOf) > 0 && !slices.Contains(r.oneOf, s) {
		*vs = append(*vs, contract.FieldViolation{Field: f, Rule: "oneof", Message: "must be one of " + strings.Join(r.oneOf, "|")})
	}
	if r.format != "" && !validFormat(r.format, s) {
		*vs = append(*vs, contract.FieldViolation{Field: f, Rule: r.format, Message: "invalid " + r.format})
	}
}

func checkNum(f string, n float64, r ruleSet, vs *[]contract.FieldViolation) {
	if math.IsNaN(n) || math.IsInf(n, 0) {
		*vs = append(*vs, contract.FieldViolation{Field: f, Rule: "finite", Message: "must be finite"})
		return
	}
	bad := func(p *float64, cond bool, rule string) {
		if p != nil && cond {
			*vs = append(*vs, contract.FieldViolation{Field: f, Rule: rule, Message: fmt.Sprintf("%s %g", rule, *p)})
		}
	}
	bad(r.min, r.min != nil && n < *r.min, "min")
	bad(r.max, r.max != nil && n > *r.max, "max")
	bad(r.gt, r.gt != nil && n <= *r.gt, "gt")
	bad(r.gte, r.gte != nil && n < *r.gte, "gte")
	bad(r.lt, r.lt != nil && n >= *r.lt, "lt")
	bad(r.lte, r.lte != nil && n > *r.lte, "lte")
}

func validFormat(format, s string) bool {
	switch format {
	case "uuid":
		if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
			return false
		}
		for i := range 36 {
			c := s[i]
			if i != 8 && i != 13 && i != 18 && i != 23 && (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
				return false
			}
		}
		return true
	case "email":
		local, dom, ok := strings.Cut(s, "@")
		return ok && local != "" && dom != "" && !strings.Contains(dom, "@") && strings.Contains(dom, ".") && !strings.ContainsAny(s, " \t\r\n")
	case "url":
		u, err := url.ParseRequestURI(s)
		return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
	case "datetime":
		_, err := time.Parse(time.RFC3339Nano, s)
		return err == nil
	default:
		return false
	}
}

func floatOf(v reflect.Value) float64 {
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return float64(v.Int())
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return float64(v.Uint())
	default:
		return v.Float()
	}
}

func isEmptyValue(v reflect.Value) bool {
	switch v.Kind() {
	case reflect.Slice, reflect.Map:
		return v.Len() == 0
	default:
		return v.IsZero()
	}
}
