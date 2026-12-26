package httpx

import (
	"bytes"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/textproto"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
)

type bindSource uint8

const (
	srcPath bindSource = iota + 1
	srcQuery
	srcHeader
)

// FieldMeta describes a single request field collected during startup compilation.
type FieldMeta struct {
	Name, Source, Type, Default, Validate string
	Required                              bool
}

type fieldBinder struct {
	name, canon, defaultVal string
	source                  bindSource
	path                    []int
	hasDefault, required    bool
	assign                  func(reflect.Value, string) error
	multi                   func(reflect.Value, []string) error
}

type bindPlan struct {
	reqEmpty, respEmpty           bool
	hasJSONBody, hasQuery         bool
	hasCustomVal, hasCustomValCtx bool
	nonJSONKeys                   map[string]struct{}
	steps                         []fieldBinder
	vals                          []valueValidator
	fields                        []FieldMeta
}

var (
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
	durationType        = reflect.TypeFor[time.Duration]()
	emptyType           = reflect.TypeFor[Empty]()
	validatorType       = reflect.TypeFor[Validator]()
	validatorCtxType    = reflect.TypeFor[ValidatorCtx]()
)

func compileBindPlan(reqType, respType reflect.Type, pattern string) (*bindPlan, error) {
	plan := &bindPlan{respEmpty: respType == emptyType}
	if reqType == emptyType {
		plan.reqEmpty = true
		return plan, nil
	}
	if reqType.Kind() != reflect.Struct {
		return nil, fmt.Errorf("request type %s must be a struct", reqType)
	}
	pathParams := map[string]bool{}
	for seg := range strings.SplitSeq(pattern, "/") {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			name := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(seg, "{"), "}"), "...")
			if name != "" && name != "$" {
				pathParams[name] = true
			}
		}
	}
	if err := walkFields(reqType, nil, pathParams, plan); err != nil {
		return nil, err
	}
	pt := reflect.PointerTo(reqType)
	plan.hasCustomVal, plan.hasCustomValCtx = pt.Implements(validatorType), pt.Implements(validatorCtxType)
	return plan, nil
}

func walkFields(t reflect.Type, prefix []int, pathParams map[string]bool, plan *bindPlan) error {
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		path := appendIndex(prefix, f.Index)
		src, name, srcName, count := extractSource(f.Tag)
		defVal, hasDef := f.Tag.Lookup("default")
		jsonTag, hasJSON := f.Tag.Lookup("json")
		valTag := f.Tag.Get("validate")
		if count > 1 || (count == 1 && hasJSON && jsonTag != "-") {
			return fmt.Errorf("field %s: conflicting source/json tags", f.Name)
		}
		if count == 0 && f.Anonymous && f.Type.Kind() == reflect.Struct && !hasJSON {
			if err := walkFields(f.Type, path, pathParams, plan); err != nil {
				return err
			}
			continue
		}
		pv, err := parseValidateRules(valTag)
		if err != nil {
			return fmt.Errorf("field %s: %w", f.Name, err)
		}
		if count == 1 {
			if name == "" || (src == srcPath && !pathParams[name]) {
				return fmt.Errorf("field %s: invalid %s tag %q", f.Name, srcName, name)
			}
			if plan.nonJSONKeys == nil {
				plan.nonJSONKeys = map[string]struct{}{}
			}
			plan.nonJSONKeys[strings.ToLower(f.Name)] = struct{}{}
			plan.nonJSONKeys[strings.ToLower(name)] = struct{}{}
			step := fieldBinder{
				name: name, canon: textproto.CanonicalMIMEHeaderKey(name),
				source: src, path: path, defaultVal: defVal, hasDefault: hasDef, required: pv.pre.required,
			}
			if src == srcQuery {
				plan.hasQuery = true
			}
			if f.Type.Kind() == reflect.Slice && f.Type.Elem().Kind() == reflect.String && src != srcPath {
				step.multi = func(v reflect.Value, raw []string) error { v.Set(reflect.ValueOf(raw)); return nil }
			} else {
				assign, err := makeAssign(f.Type)
				if err != nil {
					return fmt.Errorf("field %s: %w", f.Name, err)
				}
				if hasDef {
					if err := assign(reflect.New(f.Type).Elem(), defVal); err != nil {
						return fmt.Errorf("field %s: invalid default %q: %w", f.Name, defVal, err)
					}
				}
				step.assign = assign
			}
			plan.steps = append(plan.steps, step)
			plan.fields = append(plan.fields, FieldMeta{name, srcName, f.Type.String(), defVal, valTag, pv.pre.required})
			fvs, err := makeFieldValidators(name, f.Type, path, pv)
			if err != nil {
				return err
			}
			plan.vals = append(plan.vals, fvs...)
			continue
		}
		jname := jsonFieldName(f)
		if jname == "-" {
			continue
		}
		plan.hasJSONBody = true
		plan.fields = append(plan.fields, FieldMeta{jname, "json", f.Type.String(), defVal, valTag, pv.pre.required})
		fvs, err := makeFieldValidators(jname, f.Type, path, pv)
		if err != nil {
			return err
		}
		plan.vals = append(plan.vals, fvs...)
		if err := appendNestedStructValidators(&plan.vals, jname, f.Type, path); err != nil {
			return err
		}
	}
	return nil
}

func makeAssign(ft reflect.Type) (func(reflect.Value, string) error, error) {
	if ft.Kind() == reflect.Pointer {
		elemAssign, err := makeAssign(ft.Elem())
		if err != nil {
			return nil, err
		}
		return func(v reflect.Value, raw string) error {
			nv := reflect.New(ft.Elem())
			if err := elemAssign(nv.Elem(), raw); err != nil {
				return err
			}
			v.Set(nv)
			return nil
		}, nil
	}
	if reflect.PointerTo(ft).Implements(textUnmarshalerType) {
		return func(v reflect.Value, raw string) error {
			return v.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(raw))
		}, nil
	}
	if ft == durationType {
		return func(v reflect.Value, raw string) error {
			d, err := time.ParseDuration(raw)
			if err == nil {
				v.SetInt(int64(d))
			}
			return err
		}, nil
	}
	switch ft.Kind() {
	case reflect.String:
		return func(v reflect.Value, raw string) error { v.SetString(raw); return nil }, nil
	case reflect.Bool:
		return func(v reflect.Value, raw string) error {
			b, err := strconv.ParseBool(raw)
			if err == nil {
				v.SetBool(b)
			}
			return err
		}, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		bits := ft.Bits()
		return func(v reflect.Value, raw string) error {
			n, err := strconv.ParseInt(raw, 10, bits)
			if err == nil {
				v.SetInt(n)
			}
			return err
		}, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		bits := ft.Bits()
		return func(v reflect.Value, raw string) error {
			n, err := strconv.ParseUint(raw, 10, bits)
			if err == nil {
				v.SetUint(n)
			}
			return err
		}, nil
	case reflect.Float32, reflect.Float64:
		bits := ft.Bits()
		return func(v reflect.Value, raw string) error {
			f, err := strconv.ParseFloat(raw, bits)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				return fmt.Errorf("invalid finite float %q", raw)
			}
			v.SetFloat(f)
			return nil
		}, nil
	default:
		return nil, fmt.Errorf("unsupported bind type %s", ft)
	}
}

func (p *bindPlan) decodeJSON(r *http.Request, dst reflect.Value) error {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		return &statusError{http.StatusUnsupportedMediaType, contract.NewError(contract.KindInvalidArgument, "UNSUPPORTED_MEDIA_TYPE", "Content-Type must be application/json")}
	}
	dec := json.NewDecoder(r.Body)
	if len(p.nonJSONKeys) == 0 {
		dec.DisallowUnknownFields()
		if err := dec.Decode(dst.Addr().Interface()); err != nil && !errors.Is(err, io.EOF) {
			return jsonDecodeError(err)
		}
		if err := dec.Decode(&struct{}{}); err != io.EOF {
			return jsonDecodeError(err)
		}
		return nil
	}
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil && !errors.Is(err, io.EOF) {
		return jsonDecodeError(err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return jsonDecodeError(err)
	}
	var keys map[string]json.RawMessage
	if len(raw) > 0 && json.Unmarshal(raw, &keys) == nil {
		for k := range keys {
			if _, bad := p.nonJSONKeys[strings.ToLower(k)]; bad {
				return &statusError{http.StatusBadRequest, contract.NewError(contract.KindInvalidArgument, "INVALID_JSON", "json body cannot override path/query/header field")}
			}
		}
	}
	if len(raw) > 0 {
		d2 := json.NewDecoder(bytes.NewReader(raw))
		d2.DisallowUnknownFields()
		if err := d2.Decode(dst.Addr().Interface()); err != nil {
			return jsonDecodeError(err)
		}
	}
	return nil
}

func (p *bindPlan) bind(r *http.Request, dst reflect.Value) error {
	if p.reqEmpty {
		return nil
	}
	if p.hasJSONBody && r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0 {
		if err := p.decodeJSON(r, dst); err != nil {
			return err
		}
	}
	var violations []contract.FieldViolation
	var qvals map[string][]string
	if p.hasQuery {
		qvals = r.URL.Query()
	}
	for i := range p.steps {
		st := &p.steps[i]
		fv := dst.FieldByIndex(st.path)
		if st.multi != nil {
			vs := r.Header[st.canon]
			if st.source == srcQuery {
				vs = qvals[st.name]
			}
			if len(vs) > 0 {
				_ = st.multi(fv, vs)
			}
			continue
		}
		var raw string
		switch st.source {
		case srcPath:
			raw = r.PathValue(st.name)
		case srcQuery:
			if vs := qvals[st.name]; len(vs) > 0 {
				raw = vs[0]
			}
		case srcHeader:
			raw = r.Header.Get(st.canon)
		}
		if raw == "" && st.hasDefault {
			raw = st.defaultVal
		}
		if raw != "" {
			if err := st.assign(fv, raw); err != nil {
				violations = append(violations, contract.FieldViolation{Field: st.name, Rule: "type", Message: err.Error()})
			}
		}
	}
	for _, v := range p.vals {
		v.check(v.field, dst.FieldByIndex(v.path), &violations)
	}
	if len(violations) > 0 {
		return &statusError{http.StatusUnprocessableEntity, contract.NewError(contract.KindInvalidArgument, "VALIDATION_FAILED", "request validation failed").WithViolations(violations...)}
	}
	if p.hasCustomValCtx {
		return dst.Addr().Interface().(ValidatorCtx).ValidateWithContext(r.Context())
	}
	if p.hasCustomVal {
		return dst.Addr().Interface().(Validator).Validate()
	}
	return nil
}

func jsonDecodeError(err error) error {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return &statusError{http.StatusRequestEntityTooLarge, contract.NewError(contract.KindInvalidArgument, "PAYLOAD_TOO_LARGE", "request body too large")}
	}
	return &statusError{http.StatusBadRequest, contract.NewError(contract.KindInvalidArgument, "INVALID_JSON", "invalid JSON request body").WithCause(err)}
}

func extractSource(tag reflect.StructTag) (src bindSource, name, srcName string, count int) {
	for _, item := range []struct {
		s     bindSource
		key   string
		label string
	}{{srcPath, "path", "path"}, {srcQuery, "query", "query"}, {srcHeader, "header", "header"}} {
		if v, ok := tag.Lookup(item.key); ok {
			src, name, srcName, count = item.s, v, item.label, count+1
		}
	}
	return
}

func jsonFieldName(f reflect.StructField) string {
	tag := f.Tag.Get("json")
	if tag == "-" {
		return "-"
	}
	if name, _, _ := strings.Cut(tag, ","); name != "" {
		return name
	}
	return f.Name
}

func appendIndex(base, idx []int) []int {
	return append(slices.Grow(slices.Clone(base), len(idx)), idx...)
}
