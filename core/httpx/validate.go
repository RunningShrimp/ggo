package httpx

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/RunningShrimp/ggo/core/contract"
)

// Validator allows request structs to perform custom validation after tag checks.
type Validator interface {
	Validate() error
}

// ValidatorCtx allows request structs to perform context-aware custom validation.
type ValidatorCtx interface {
	ValidateWithContext(ctx context.Context) error
}

type validateRules struct {
	required         bool
	min, max         *float64
	gt, gte, lt, lte *float64
	oneOf            []string
	format           string
	dive             bool
}

func parseValidateRules(tag string) (validateRules, error) {
	var r validateRules
	if tag == "" {
		return r, nil
	}
	for part := range strings.SplitSeq(tag, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, val, hasVal := strings.Cut(part, "=")
		switch key {
		case "omitempty", "required", "dive", "uuid", "email", "url", "datetime":
			if hasVal {
				return r, fmt.Errorf("validate rule %q must not have a value", key)
			}
			switch key {
			case "required":
				r.required = true
			case "dive":
				r.dive = true
			case "uuid", "email", "url", "datetime":
				r.format = key
			}
		case "min", "max", "gt", "gte", "lt", "lte":
			if !hasVal {
				return r, fmt.Errorf("validate rule %q missing value", key)
			}
			f, err := strconv.ParseFloat(val, 64)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				return r, fmt.Errorf("invalid %s rule %q: must be a finite number", key, part)
			}
			*numRuleSlot(&r, key) = &f
		case "oneof":
			if !hasVal || val == "" {
				return r, fmt.Errorf("validate rule %q requires values", key)
			}
			parts := strings.Split(val, "|")
			for _, p := range parts {
				if p == "" {
					return r, fmt.Errorf("validate rule %q contains empty value", part)
				}
			}
			r.oneOf = parts
		default:
			return r, fmt.Errorf("unknown validate rule %q", key)
		}
	}
	return r, nil
}

type valFn func(field string, v reflect.Value, out *[]contract.FieldViolation)

type valueValidator struct {
	field string
	path  []int
	check valFn
}

func makeFieldValidators(field string, ft reflect.Type, path []int, rules validateRules, addRequired bool) ([]valueValidator, error) {
	var out []valueValidator
	add := func(fn valFn) {
		out = append(out, valueValidator{field: field, path: path, check: fn})
	}
	if addRequired {
		add(func(f string, v reflect.Value, vs *[]contract.FieldViolation) {
			if isEmptyValue(v) {
				*vs = append(*vs, contract.FieldViolation{Field: f, Rule: "required", Message: "must not be empty"})
			}
		})
	}
	if rules.dive {
		if ft.Kind() != reflect.Slice && ft.Kind() != reflect.Array {
			return nil, fmt.Errorf("field %q: dive requires slice or array, got %s", field, ft.Kind())
		}
		elemFn, err := buildElemValidator(ft.Elem(), rules, field)
		if err != nil {
			return nil, err
		}
		add(func(f string, v reflect.Value, vs *[]contract.FieldViolation) {
			for i := 0; i < v.Len(); i++ {
				elemFn(fmt.Sprintf("%s[%d]", f, i), v.Index(i), vs)
			}
		})
		return out, nil
	}
	elemRules, err := buildScalarValidator(ft, rules, field)
	if err != nil {
		return nil, err
	}
	if elemRules != nil {
		add(elemRules)
	}
	return out, nil
}

func buildElemValidator(et reflect.Type, rules validateRules, field string) (valFn, error) {
	base := et
	isPtr := base.Kind() == reflect.Pointer
	if isPtr {
		base = base.Elem()
	}
	if base.Kind() == reflect.Struct {
		nested, err := compileStructValidators(base)
		if err != nil {
			return nil, err
		}
		if len(nested) == 0 {
			return func(string, reflect.Value, *[]contract.FieldViolation) {}, nil
		}
		return func(f string, v reflect.Value, vs *[]contract.FieldViolation) {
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
	fn, err := buildScalarValidator(et, rules, field)
	if err != nil {
		return nil, err
	}
	if fn == nil {
		return func(string, reflect.Value, *[]contract.FieldViolation) {}, nil
	}
	return fn, nil
}

func compileStructValidators(t reflect.Type) ([]valueValidator, error) {
	var vals []valueValidator
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name := jsonFieldName(f)
		if name == "-" {
			name = f.Name
		}
		rules, err := parseValidateRules(f.Tag.Get("validate"))
		if err != nil {
			return nil, fmt.Errorf("field %s: %w", name, err)
		}
		fvs, err := makeFieldValidators(name, f.Type, []int{i}, rules, rules.required)
		if err != nil {
			return nil, err
		}
		vals = append(vals, fvs...)
	}
	return vals, nil
}

func buildScalarValidator(ft reflect.Type, rules validateRules, field string) (valFn, error) {
	isPtr := ft.Kind() == reflect.Pointer
	base := ft
	if isPtr {
		base = ft.Elem()
	}
	kind := base.Kind()
	if rules.format != "" && kind != reflect.String {
		return nil, fmt.Errorf("field %q: rule %q requires string, got %s", field, rules.format, ft)
	}
	hasNum := rules.gt != nil || rules.gte != nil || rules.lt != nil || rules.lte != nil
	isNum := kind >= reflect.Int && kind <= reflect.Float64 && kind != reflect.Uintptr
	if hasNum && !isNum {
		return nil, fmt.Errorf("field %q: numeric comparison requires numeric type, got %s", field, ft)
	}
	if (rules.min != nil || rules.max != nil) && !isNum && kind != reflect.String && kind != reflect.Slice && kind != reflect.Map && kind != reflect.Array {
		return nil, fmt.Errorf("field %q: min/max unsupported for %s", field, ft)
	}
	if len(rules.oneOf) > 0 && kind != reflect.String {
		return nil, fmt.Errorf("field %q: oneof requires string, got %s", field, ft)
	}
	if rules.format == "" && !hasNum && rules.min == nil && rules.max == nil && len(rules.oneOf) == 0 {
		return nil, nil
	}
	return func(f string, v reflect.Value, vs *[]contract.FieldViolation) {
		if isPtr {
			if v.IsNil() {
				return
			}
			v = v.Elem()
		}
		switch kind {
		case reflect.String:
			s := v.String()
			checkString(f, s, rules, vs)
		case reflect.Slice, reflect.Map, reflect.Array:
			n := float64(v.Len())
			if rules.min != nil && n < *rules.min {
				*vs = append(*vs, contract.FieldViolation{Field: f, Rule: "min", Message: fmt.Sprintf("min length %g", *rules.min)})
			}
			if rules.max != nil && n > *rules.max {
				*vs = append(*vs, contract.FieldViolation{Field: f, Rule: "max", Message: fmt.Sprintf("max length %g", *rules.max)})
			}
		default:
			if isNum {
				checkNum(f, floatOf(v), rules, vs)
			}
		}
	}, nil
}

func checkString(f, s string, rules validateRules, vs *[]contract.FieldViolation) {
	if rules.min != nil || rules.max != nil {
		n := float64(utf8.RuneCountInString(s))
		if rules.min != nil && n < *rules.min {
			*vs = append(*vs, contract.FieldViolation{Field: f, Rule: "min", Message: fmt.Sprintf("min length %g", *rules.min)})
		}
		if rules.max != nil && n > *rules.max {
			*vs = append(*vs, contract.FieldViolation{Field: f, Rule: "max", Message: fmt.Sprintf("max length %g", *rules.max)})
		}
	}
	if len(rules.oneOf) > 0 && !containsStr(rules.oneOf, s) {
		*vs = append(*vs, contract.FieldViolation{Field: f, Rule: "oneof", Message: "must be one of " + strings.Join(rules.oneOf, "|")})
	}
	if rules.format != "" && !validFormat(rules.format, s) {
		*vs = append(*vs, contract.FieldViolation{Field: f, Rule: rules.format, Message: "invalid " + rules.format})
	}
}

func numRuleSlot(r *validateRules, key string) **float64 {
	switch key {
	case "min":
		return &r.min
	case "max":
		return &r.max
	case "gt":
		return &r.gt
	case "gte":
		return &r.gte
	case "lt":
		return &r.lt
	default:
		return &r.lte
	}
}

func checkNum(f string, n float64, r validateRules, vs *[]contract.FieldViolation) {
	if r.min != nil && n < *r.min {
		*vs = append(*vs, contract.FieldViolation{Field: f, Rule: "min", Message: fmt.Sprintf("min %g", *r.min)})
	}
	if r.max != nil && n > *r.max {
		*vs = append(*vs, contract.FieldViolation{Field: f, Rule: "max", Message: fmt.Sprintf("max %g", *r.max)})
	}
	if r.gt != nil && n <= *r.gt {
		*vs = append(*vs, contract.FieldViolation{Field: f, Rule: "gt", Message: fmt.Sprintf("gt %g", *r.gt)})
	}
	if r.gte != nil && n < *r.gte {
		*vs = append(*vs, contract.FieldViolation{Field: f, Rule: "gte", Message: fmt.Sprintf("gte %g", *r.gte)})
	}
	if r.lt != nil && n >= *r.lt {
		*vs = append(*vs, contract.FieldViolation{Field: f, Rule: "lt", Message: fmt.Sprintf("lt %g", *r.lt)})
	}
	if r.lte != nil && n > *r.lte {
		*vs = append(*vs, contract.FieldViolation{Field: f, Rule: "lte", Message: fmt.Sprintf("lte %g", *r.lte)})
	}
}

func validFormat(format, s string) bool {
	switch format {
	case "uuid":
		if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
			return false
		}
		for i := 0; i < 36; i++ {
			if i == 8 || i == 13 || i == 18 || i == 23 {
				continue
			}
			c := s[i]
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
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
		if _, err := time.Parse(time.RFC3339, s); err == nil {
			return true
		}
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

func containsStr(ss []string, s string) bool {
	for _, item := range ss {
		if item == s {
			return true
		}
	}
	return false
}
