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

type viols = []contract.FieldViolation
type valFn func(context.Context, string, rawRoot, viols) (viols, error)

type numBound struct {
	f          float64
	raw        string
	i64        int64
	u64        uint64
	isInt, isU bool
	rat        *big.Rat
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

func checkBounds(rs *ruleSet) error {
	type bnd struct {
		nb     *numBound
		op     string
		strict bool
	}
	lows := [3]bnd{{rs.min, "min", false}, {rs.gte, "gte", false}, {rs.gt, "gt", true}}
	highs := [3]bnd{{rs.max, "max", false}, {rs.lte, "lte", false}, {rs.lt, "lt", true}}
	for _, lo := range lows {
		for _, hi := range highs {
			if lo.nb == nil || hi.nb == nil {
				continue
			}
			if c := cmpBounds(lo.nb, hi.nb); c > 0 || (c == 0 && (lo.strict || hi.strict)) {
				return fmt.Errorf("impossible validate bounds %s=%s and %s=%s", lo.op, lo.nb.raw, hi.op, hi.nb.raw)
			}
		}
	}
	return nil
}

func parseValidateRules(tag string) (parsedValidate, error) {
	var pv parsedValidate
	cur := &pv.pre
	for part := range strings.SplitSeq(tag, ",") {
		if part = strings.TrimSpace(part); part == "" {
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
			} else if cur.format != "" && cur.format != key {
				return pv, fmt.Errorf("conflicting validate format rules %q and %q", cur.format, key)
			} else {
				cur.format = key
			}
		case "min", "max", "gt", "gte", "lt", "lte":
			f, err := strconv.ParseFloat(val, 64)
			if !hasVal || strings.ContainsRune(val, '_') || err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				return pv, fmt.Errorf("invalid %s rule %q: must be a finite number", key, part)
			}
			nb := &numBound{f: f, raw: val}
			nb.rat, _ = new(big.Rat).SetString(val)
			nb.i64, err = strconv.ParseInt(val, 10, 64)
			nb.isInt = err == nil
			nb.u64, err = strconv.ParseUint(val, 10, 64)
			nb.isU = err == nil
			slots := map[string]**numBound{"min": &cur.min, "max": &cur.max, "gt": &cur.gt,
				"gte": &cur.gte, "lt": &cur.lt, "lte": &cur.lte}
			if *slots[key] != nil {
				return pv, fmt.Errorf("duplicate validate rule %q", key)
			}
			*slots[key] = nb
		case "oneof":
			parts := strings.Split(val, "|")
			if !hasVal || val == "" || slices.Contains(parts, "") || len(cur.oneOf) > 0 {
				return pv, fmt.Errorf("invalid or duplicate validate rule %q", part)
			}
			cur.oneOf = parts
		default:
			return pv, fmt.Errorf("unknown validate rule %q", key)
		}
	}
	if err := checkBounds(&pv.pre); err != nil {
		return pv, err
	}
	return pv, checkBounds(&pv.post)
}

type valueValidator struct {
	field    string
	fp       fieldPath
	check    valFn
	required bool
}

type compiledStruct struct {
	vals                          []valueValidator
	hasCustomVal, hasCustomValCtx bool
}

func reqViolation(f string) contract.FieldViolation {
	return contract.FieldViolation{Field: f, Rule: "required", Message: "must not be empty"}
}

func makeReqCheck(ft reflect.Type) (valFn, error) {
	isEmpty, err := makeIsEmpty(ft, true)
	if err != nil {
		return nil, err
	}
	return func(_ context.Context, f string, r rawRoot, vs viols) (viols, error) {
		if isEmpty(r) {
			return append(vs, reqViolation(f)), nil
		}
		return vs, nil
	}, nil
}

func (b *planBuilder) fieldVals(f string, ft reflect.Type, fp fieldPath, pv parsedValidate) ([]valueValidator, error) {
	var out []valueValidator
	if pv.pre.required {
		fn, err := makeReqCheck(ft)
		if err != nil {
			return nil, fmt.Errorf("field %q: %w", f, err)
		}
		out = append(out, valueValidator{field: f, fp: fp, check: fn, required: true})
	}
	if fn, err := buildScalarValidator(ft, pv.pre, f); err != nil {
		return nil, err
	} else if fn != nil {
		out = append(out, valueValidator{field: f, fp: fp, check: fn})
	}
	if !pv.dive {
		return out, nil
	}
	if ft.Kind() != reflect.Slice && ft.Kind() != reflect.Array {
		return nil, fmt.Errorf("field %q: dive requires slice or array, got %s", f, ft.Kind())
	}
	elemFn, err := b.buildElemValidator(ft.Elem(), pv.post, f)
	if err != nil {
		return nil, err
	}
	diveFn, err := makeDiveCaller(ft, elemFn)
	if err != nil {
		return nil, fmt.Errorf("field %q: %w", f, err)
	}
	return append(out, valueValidator{field: f, fp: fp, check: diveFn}), nil
}

func (b *planBuilder) buildElemValidator(et reflect.Type, rules ruleSet, field string) (valFn, error) {
	nested, err := b.compileNestedStruct(et)
	if err != nil {
		return nil, err
	}
	scalar, err := buildScalarValidator(et, rules, field)
	if err != nil {
		return nil, err
	}
	var isEmpty func(rawRoot) bool
	if rules.required || rules.omitempty {
		if isEmpty, err = makeIsEmpty(et, true); err != nil {
			return nil, fmt.Errorf("field %q: %w", field, err)
		}
	}
	return func(ctx context.Context, f string, r rawRoot, vs viols) (viols, error) {
		if rules.required && isEmpty(r) {
			return append(vs, reqViolation(f)), nil
		}
		if rules.omitempty && isEmpty(r) {
			return vs, nil
		}
		if scalar != nil {
			vs, _ = scalar(ctx, f, r, vs)
		}
		if nested != nil {
			return nested(ctx, f, r, vs)
		}
		return vs, nil
	}, nil
}

func appendCustomViolation(field string, err error, fromCtx bool, vs viols) (viols, error) {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return nil, err
	}
	msg := err.Error()
	if ce, ok := errors.AsType[*contract.Error](err); ok && ce != nil {
		if ce.Kind().Public() {
			msg = ce.Message()
		} else {
			msg = "invalid value"
		}
	} else if fromCtx {
		msg = "invalid value"
	}
	return append(vs, contract.FieldViolation{Field: field, Rule: "custom", Message: msg}), nil
}

func unwrapPtr(ft reflect.Type) (reflect.Type, bool) {
	if ft.Kind() == reflect.Pointer {
		return ft.Elem(), true
	}
	return ft, false
}

// compileNestedStruct compiles field and custom validators for a struct or *struct
// using a lazy indirect *compiledStruct map so recursive types validate at every depth.
func (b *planBuilder) compileNestedStruct(ft reflect.Type) (valFn, error) {
	base, isPtr := unwrapPtr(ft)
	if base.Kind() != reflect.Struct || reflect.PointerTo(base).Implements(textUnmarshalerType) {
		return nil, nil
	}
	cs, seen := b.compiled[base]
	if !seen {
		pt := reflect.PointerTo(base)
		cs = &compiledStruct{hasCustomVal: pt.Implements(validatorType), hasCustomValCtx: pt.Implements(validatorCtxType)}
		b.compiled[base] = cs
		if err := b.walkStruct(base, fieldPath{}, nil, &cs.vals); err != nil {
			return nil, err
		}
	}
	if !seen && len(cs.vals) == 0 && !cs.hasCustomVal && !cs.hasCustomValCtx {
		return nil, nil
	}
	custom := makeCustomCaller(base, cs.hasCustomVal, cs.hasCustomValCtx)
	return func(ctx context.Context, f string, r rawRoot, vs viols) (viols, error) {
		cur, ok := r, true
		if isPtr {
			cur, ok = derefPtr(r)
		}
		if !ok {
			return vs, nil
		}
		var err error
		if vs, err = evalVals(ctx, f, cur, cs.vals, nil, vs); err != nil {
			return nil, err
		}
		if custom != nil {
			return custom(ctx, f, cur, vs)
		}
		return vs, nil
	}, nil
}

func buildScalarValidator(ft reflect.Type, r ruleSet, field string) (valFn, error) {
	base, isPtr := unwrapPtr(ft)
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
	isLen := kind == reflect.String || kind == reflect.Slice || kind == reflect.Map || kind == reflect.Array
	if hasLen && !isNum && !isLen {
		return nil, fmt.Errorf("field %q: min/max unsupported for %s", field, ft)
	}
	if hasLen && !isNum {
		for _, b := range [2]struct {
			lbl string
			nb  *numBound
		}{{"min", r.min}, {"max", r.max}} {
			if b.nb != nil && (!b.nb.isInt || b.nb.i64 < 0) {
				return nil, fmt.Errorf("field %q: %s length bound %q must be a non-negative int", field, b.lbl, b.nb.raw)
			}
		}
	}
	if r.format == "" && !hasNum && !hasLen && len(r.oneOf) == 0 {
		return nil, nil
	}
	var isEmpty func(rawRoot) bool
	var err error
	if r.omitempty {
		if isEmpty, err = makeIsEmpty(base, false); err != nil {
			return nil, fmt.Errorf("field %q: %w", field, err)
		}
	}
	var check func(string, rawRoot, viols) viols
	switch kind {
	case reflect.String:
		if err := checkSize[string](base); err != nil {
			return nil, fmt.Errorf("field %q: %w", field, err)
		}
		check = func(f string, er rawRoot, vs viols) viols {
			return checkString(f, readString(er), r, vs)
		}
	case reflect.Slice, reflect.Map, reflect.Array:
		getLen, err := makeLenGetter(base)
		if err != nil {
			return nil, fmt.Errorf("field %q: %w", field, err)
		}
		check = func(f string, er rawRoot, vs viols) viols { return checkLen(f, getLen(er), r, vs) }
	default:
		ops, err := lookupNum(base)
		if err != nil {
			return nil, fmt.Errorf("field %q: %w", field, err)
		}
		check = func(f string, er rawRoot, vs viols) viols { return checkNumValue(f, ops.num(er), r, vs) }
	}
	return func(_ context.Context, f string, root rawRoot, vs viols) (viols, error) {
		er, ok := root, true
		if isPtr {
			er, ok = derefPtr(root)
		}
		if !ok || (r.omitempty && isEmpty(er)) {
			return vs, nil
		}
		return check(f, er, vs), nil
	}, nil
}

func checkLen(f string, l int, r ruleSet, vs viols) viols {
	if r.min != nil && int64(l) < r.min.i64 {
		vs = append(vs, contract.FieldViolation{Field: f, Rule: "min", Message: fmt.Sprintf("min length %d", r.min.i64)})
	}
	if r.max != nil && int64(l) > r.max.i64 {
		vs = append(vs, contract.FieldViolation{Field: f, Rule: "max", Message: fmt.Sprintf("max length %d", r.max.i64)})
	}
	return vs
}

func checkString(f, s string, r ruleSet, vs viols) viols {
	if r.min != nil || r.max != nil {
		vs = checkLen(f, utf8.RuneCountInString(s), r, vs)
	}
	if len(r.oneOf) > 0 && !slices.Contains(r.oneOf, s) {
		msg := "must be one of " + strings.Join(r.oneOf, "|")
		vs = append(vs, contract.FieldViolation{Field: f, Rule: "oneof", Message: msg})
	}
	if r.format != "" && !validFormat(r.format, s) {
		vs = append(vs, contract.FieldViolation{Field: f, Rule: r.format, Message: "invalid " + r.format})
	}
	return vs
}

func cmpNum(v numVal, b *numBound) int {
	if v.isInt {
		if b.isInt {
			return cmp.Compare(v.i64, b.i64)
		}
		if b.rat != nil {
			return new(big.Rat).SetInt64(v.i64).Cmp(b.rat)
		}
		return cmp.Compare(float64(v.i64), b.f)
	}
	if v.isU {
		if b.isU {
			return cmp.Compare(v.u64, b.u64)
		}
		if b.rat != nil {
			return new(big.Rat).SetUint64(v.u64).Cmp(b.rat)
		}
		return cmp.Compare(float64(v.u64), b.f)
	}
	return cmp.Compare(v.f64, b.f)
}

func checkNumValue(f string, v numVal, r ruleSet, vs viols) viols {
	if v.isFlt && (math.IsNaN(v.f64) || math.IsInf(v.f64, 0)) {
		return append(vs, contract.FieldViolation{Field: f, Rule: "finite", Message: "must be finite"})
	}
	checks := [6]struct {
		p    *numBound
		rule string
	}{{r.min, "min"}, {r.max, "max"}, {r.gt, "gt"}, {r.gte, "gte"}, {r.lt, "lt"}, {r.lte, "lte"}}
	for _, c := range checks {
		if c.p == nil {
			continue
		}
		ord := cmpNum(v, c.p)
		bad := (c.rule == "min" || c.rule == "gte") && ord < 0 || (c.rule == "max" || c.rule == "lte") && ord > 0 ||
			c.rule == "gt" && ord <= 0 || c.rule == "lt" && ord >= 0
		if bad {
			vs = append(vs, contract.FieldViolation{Field: f, Rule: c.rule, Message: c.rule + " " + c.p.raw})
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
			if i != 8 && i != 13 && i != 18 && i != 23 &&
				(c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
				return false
			}
		}
		return true
	case "email":
		if strings.IndexFunc(s, func(r rune) bool { return r <= 0x20 || r == 0x7f }) != -1 {
			return false
		}
		local, dom, ok := strings.Cut(s, "@")
		return ok && local != "" && !strings.Contains(dom, "@") && validEmailDomain(dom)
	case "url":
		u, err := url.ParseRequestURI(s)
		return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
	case "datetime":
		_, err := time.Parse(time.RFC3339Nano, s)
		return err == nil
	}
	return false
}
