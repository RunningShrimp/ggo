package httpx

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"math/big"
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

type numBound struct {
	f     float64
	raw   string
	i64   int64
	isInt bool
	u64   uint64
	isU   bool
	rat   *big.Rat
}

type ruleSet struct {
	required, omitempty bool
	min, max            *numBound
	gt, gte, lt, lte    *numBound
	oneOf               []string
	format              string
}

type parsedValidate struct {
	pre, post ruleSet
	dive      bool
}

func cmpBounds(a, b *numBound) int {
	if a.rat != nil && b.rat != nil {
		return a.rat.Cmp(b.rat)
	}
	return cmp.Compare(a.f, b.f)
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
			if key == "omitempty" {
				cur.omitempty = true
			} else if key == "required" {
				cur.required = true
			} else {
				if cur.format != "" && cur.format != key {
					return pv, fmt.Errorf("conflicting validate format rules %q and %q", cur.format, key)
				}
				cur.format = key
			}
		case "min", "max", "gt", "gte", "lt", "lte":
			f, err := strconv.ParseFloat(val, 64)
			if !hasVal || err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				return pv, fmt.Errorf("invalid %s rule %q: must be a finite number", key, part)
			}
			nb := &numBound{f: f, raw: val}
			nb.rat, _ = new(big.Rat).SetString(val)
			if i, ie := strconv.ParseInt(val, 10, 64); ie == nil {
				nb.i64, nb.isInt = i, true
			}
			if u, ue := strconv.ParseUint(val, 10, 64); ue == nil {
				nb.u64, nb.isU = u, true
			}
			slots := map[string]**numBound{"min": &cur.min, "max": &cur.max, "gt": &cur.gt, "gte": &cur.gte, "lt": &cur.lt, "lte": &cur.lte}
			if *slots[key] != nil {
				return pv, fmt.Errorf("duplicate validate rule %q", key)
			}
			*slots[key] = nb
		case "oneof":
			parts := strings.Split(val, "|")
			if !hasVal || val == "" || slices.Contains(parts, "") {
				return pv, fmt.Errorf("invalid validate rule %q", part)
			}
			if len(cur.oneOf) > 0 {
				return pv, fmt.Errorf("duplicate validate rule %q", key)
			}
			cur.oneOf = parts
		default:
			return pv, fmt.Errorf("unknown validate rule %q", key)
		}
	}
	for _, rs := range []*ruleSet{&pv.pre, &pv.post} {
		if rs.min != nil && rs.max != nil && cmpBounds(rs.min, rs.max) > 0 {
			return pv, fmt.Errorf("validate min=%s exceeds max=%s", rs.min.raw, rs.max.raw)
		}
	}
	return pv, nil
}

type valFn func(ctx context.Context, field string, v reflect.Value, out []contract.FieldViolation) []contract.FieldViolation

type valueValidator struct {
	field string
	path  []int
	check valFn
}

type compiledStruct struct {
	vals            []valueValidator
	hasCustomVal    bool
	hasCustomValCtx bool
}

func isEmptyOrEmptyStringPtr(v reflect.Value) bool {
	if isEmptyValue(v) {
		return true
	}
	return v.Kind() == reflect.Pointer && v.Elem().Kind() == reflect.String && v.Elem().String() == ""
}

func reqCheck(_ context.Context, f string, v reflect.Value, vs []contract.FieldViolation) []contract.FieldViolation {
	if isEmptyOrEmptyStringPtr(v) {
		return append(vs, contract.FieldViolation{Field: f, Rule: "required", Message: "must not be empty"})
	}
	return vs
}

func makeFieldValidators(field string, ft reflect.Type, path []int, pv parsedValidate, compiled map[reflect.Type]*compiledStruct) ([]valueValidator, error) {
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
	elemFn, err := buildElemValidator(ft.Elem(), pv.post, field, compiled)
	if err != nil {
		return nil, err
	}
	add(func(ctx context.Context, f string, v reflect.Value, vs []contract.FieldViolation) []contract.FieldViolation {
		for i := range v.Len() {
			vs = elemFn(ctx, fmt.Sprintf("%s[%d]", f, i), v.Index(i), vs)
		}
		return vs
	})
	return out, nil
}

func buildElemValidator(et reflect.Type, rules ruleSet, field string, compiled map[reflect.Type]*compiledStruct) (valFn, error) {
	nested, err := compileNestedStruct(et, compiled)
	if err != nil {
		return nil, err
	}
	scalar, err := buildScalarValidator(et, rules, field)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, f string, v reflect.Value, vs []contract.FieldViolation) []contract.FieldViolation {
		if rules.required {
			vs = reqCheck(ctx, f, v, vs)
			if isEmptyOrEmptyStringPtr(v) {
				return vs
			}
		}
		if rules.omitempty && isEmptyOrEmptyStringPtr(v) {
			return vs
		}
		if scalar != nil {
			vs = scalar(ctx, f, v, vs)
		}
		if nested != nil {
			vs = nested(ctx, f, v, vs)
		}
		return vs
	}, nil
}

func appendCustomViolation(field string, err error, vs []contract.FieldViolation) []contract.FieldViolation {
	msg := err.Error()
	if ce, ok := errors.AsType[*contract.Error](err); ok && ce != nil {
		if ce.Kind().Public() && ce.Kind() != contract.KindUnavailable {
			msg = ce.Message()
		} else {
			msg = "invalid value"
		}
	}
	return append(vs, contract.FieldViolation{Field: field, Rule: "custom", Message: msg})
}

func checkCustomValidators(ctx context.Context, field string, v reflect.Value, hasVal, hasValCtx bool, vs []contract.FieldViolation) []contract.FieldViolation {
	if (!hasVal && !hasValCtx) || !v.CanAddr() {
		return vs
	}
	inst := v.Addr().Interface()
	if hasVal {
		if err := inst.(Validator).Validate(); err != nil {
			vs = appendCustomViolation(field, err, vs)
		}
	}
	if hasValCtx {
		if err := inst.(ValidatorCtx).ValidateWithContext(ctx); err != nil {
			vs = appendCustomViolation(field, err, vs)
		}
	}
	return vs
}

// compileNestedStruct compiles field and custom validators for a struct or *struct
// using a lazy indirect *compiledStruct map so recursive types validate at every depth.
func compileNestedStruct(ft reflect.Type, compiled map[reflect.Type]*compiledStruct) (valFn, error) {
	isPtr := ft.Kind() == reflect.Pointer
	base := ft
	if isPtr {
		base = ft.Elem()
	}
	if base.Kind() != reflect.Struct || reflect.PointerTo(base).Implements(textUnmarshalerType) {
		return nil, nil
	}
	cs, seen := compiled[base]
	if !seen {
		pt := reflect.PointerTo(base)
		cs = &compiledStruct{
			hasCustomVal:    pt.Implements(validatorType),
			hasCustomValCtx: pt.Implements(validatorCtxType),
		}
		compiled[base] = cs
		if err := walkStruct(base, nil, nil, nil, &cs.vals, compiled, map[reflect.Type]bool{}); err != nil {
			return nil, err
		}
	}
	if !seen && len(cs.vals) == 0 && !cs.hasCustomVal && !cs.hasCustomValCtx {
		return nil, nil
	}
	return func(ctx context.Context, f string, v reflect.Value, vs []contract.FieldViolation) []contract.FieldViolation {
		if isPtr {
			if v.IsNil() {
				return vs
			}
			v = v.Elem()
		}
		for _, nv := range cs.vals {
			vs = nv.check(ctx, f+"."+nv.field, v.FieldByIndex(nv.path), vs)
		}
		return checkCustomValidators(ctx, f, v, cs.hasCustomVal, cs.hasCustomValCtx, vs)
	}, nil
}

func validateLenBound(field, label string, nb *numBound) error {
	if nb == nil {
		return nil
	}
	if !nb.isInt || nb.i64 < 0 {
		return fmt.Errorf("field %q: %s length bound %q must be a non-negative integer", field, label, nb.raw)
	}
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
	if (r.format != "" || len(r.oneOf) > 0) && kind != reflect.String {
		return nil, fmt.Errorf("field %q: string rule requires string, got %s", field, ft)
	}
	if hasNum && !isNum {
		return nil, fmt.Errorf("field %q: numeric rule requires numeric type, got %s", field, ft)
	}
	if hasLen && !isNum && kind != reflect.String && kind != reflect.Slice && kind != reflect.Map && kind != reflect.Array {
		return nil, fmt.Errorf("field %q: min/max unsupported for %s", field, ft)
	}
	if hasLen && !isNum {
		if err := validateLenBound(field, "min", r.min); err != nil {
			return nil, err
		}
		if err := validateLenBound(field, "max", r.max); err != nil {
			return nil, err
		}
	}
	if r.format == "" && !hasNum && !hasLen && len(r.oneOf) == 0 {
		return nil, nil
	}
	return func(_ context.Context, f string, v reflect.Value, vs []contract.FieldViolation) []contract.FieldViolation {
		if isPtr {
			if v.IsNil() {
				return vs
			}
			v = v.Elem()
		}
		if r.omitempty && isEmptyValue(v) {
			return vs
		}
		switch kind {
		case reflect.String:
			return checkString(f, v.String(), r, vs)
		case reflect.Slice, reflect.Map, reflect.Array:
			return checkLen(f, v.Len(), r, vs)
		default:
			return checkNumValue(f, v, r, vs)
		}
	}, nil
}

func checkLen(f string, l int, r ruleSet, vs []contract.FieldViolation) []contract.FieldViolation {
	if r.min != nil && int64(l) < r.min.i64 {
		vs = append(vs, contract.FieldViolation{Field: f, Rule: "min", Message: fmt.Sprintf("min length %d", r.min.i64)})
	}
	if r.max != nil && int64(l) > r.max.i64 {
		vs = append(vs, contract.FieldViolation{Field: f, Rule: "max", Message: fmt.Sprintf("max length %d", r.max.i64)})
	}
	return vs
}

func checkString(f, s string, r ruleSet, vs []contract.FieldViolation) []contract.FieldViolation {
	if r.min != nil || r.max != nil {
		vs = checkLen(f, utf8.RuneCountInString(s), r, vs)
	}
	if len(r.oneOf) > 0 && !slices.Contains(r.oneOf, s) {
		vs = append(vs, contract.FieldViolation{Field: f, Rule: "oneof", Message: "must be one of " + strings.Join(r.oneOf, "|")})
	}
	if r.format != "" && !validFormat(r.format, s) {
		vs = append(vs, contract.FieldViolation{Field: f, Rule: r.format, Message: "invalid " + r.format})
	}
	return vs
}

func cmpNum(v reflect.Value, b *numBound) int {
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if b.isInt {
			return cmp.Compare(v.Int(), b.i64)
		}
		if b.rat != nil {
			return new(big.Rat).SetInt64(v.Int()).Cmp(b.rat)
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if b.isU {
			return cmp.Compare(v.Uint(), b.u64)
		}
		if b.rat != nil {
			return new(big.Rat).SetUint64(v.Uint()).Cmp(b.rat)
		}
	}
	return cmp.Compare(floatOf(v), b.f)
}

func checkNumValue(f string, v reflect.Value, r ruleSet, vs []contract.FieldViolation) []contract.FieldViolation {
	if v.Kind() == reflect.Float32 || v.Kind() == reflect.Float64 {
		n := v.Float()
		if math.IsNaN(n) || math.IsInf(n, 0) {
			return append(vs, contract.FieldViolation{Field: f, Rule: "finite", Message: "must be finite"})
		}
	}
	for _, c := range []struct {
		p    *numBound
		rule string
	}{
		{r.min, "min"}, {r.max, "max"},
		{r.gt, "gt"}, {r.gte, "gte"},
		{r.lt, "lt"}, {r.lte, "lte"},
	} {
		if c.p == nil {
			continue
		}
		ord := cmpNum(v, c.p)
		bad := (c.rule == "min" || c.rule == "gte") && ord < 0 ||
			(c.rule == "max" || c.rule == "lte") && ord > 0 ||
			c.rule == "gt" && ord <= 0 ||
			c.rule == "lt" && ord >= 0
		if bad {
			vs = append(vs, contract.FieldViolation{Field: f, Rule: c.rule, Message: fmt.Sprintf("%s %s", c.rule, c.p.raw)})
		}
	}
	return vs
}

func isASCIIAlphaNum(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func validEmailDomain(dom string) bool {
	labels := strings.Split(dom, ".")
	if len(dom) > 253 || len(labels) < 2 {
		return false
	}
	for _, label := range labels {
		if len(label) == 0 || len(label) > 63 || !isASCIIAlphaNum(label[0]) || !isASCIIAlphaNum(label[len(label)-1]) {
			return false
		}
		for i := range len(label) {
			if !isASCIIAlphaNum(label[i]) && label[i] != '-' {
				return false
			}
		}
	}
	return strings.ContainsAny(labels[len(labels)-1], "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ")
}

func validFormat(format, s string) bool {
	switch format {
	case "uuid":
		if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
			return false
		}
		for i := range 36 {
			c := s[i]
			if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') && i != 8 && i != 13 && i != 18 && i != 23 {
				return false
			}
		}
		return true
	case "email":
		if strings.IndexFunc(s, func(r rune) bool { return r <= 0x20 || r == 0x7f }) != -1 {
			return false
		}
		local, dom, ok := strings.Cut(s, "@")
		if !ok || local == "" || strings.Contains(dom, "@") {
			return false
		}
		return validEmailDomain(dom)
	case "url":
		u, err := url.ParseRequestURI(s)
		return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
	case "datetime":
		_, err := time.Parse(time.RFC3339Nano, s)
		return err == nil
	}
	return false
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
	if v.Kind() == reflect.Slice || v.Kind() == reflect.Map {
		return v.Len() == 0
	}
	return v.IsZero()
}
