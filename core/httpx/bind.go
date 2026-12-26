package httpx

import (
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	srcJSON bindSource = iota
	srcPath
	srcQuery
	srcHeader
)

// FieldMeta describes a single request field collected during startup compilation.
type FieldMeta struct {
	Name     string
	Source   string
	Type     string
	Required bool
	Default  string
	Validate string
}

type fieldBinder struct {
	name       string
	canon      string
	source     bindSource
	path       []int
	defaultVal string
	hasDefault bool
	required   bool
	assign     func(reflect.Value, string) error
	multi      func(reflect.Value, []string) error
}

type bindPlan struct {
	reqEmpty        bool
	respEmpty       bool
	hasJSONBody     bool
	hasQuery        bool
	hasCustomVal    bool
	hasCustomValCtx bool
	steps           []fieldBinder
	vals            []valueValidator
	fields          []FieldMeta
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
	plan.hasCustomVal = pt.Implements(validatorType)
	plan.hasCustomValCtx = pt.Implements(validatorCtxType)
	return plan, nil
}

func walkFields(t reflect.Type, prefix []int, pathParams map[string]bool, plan *bindPlan) error {
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		path := appendIndex(prefix, f.Index)
		src, name, srcName, srcCount := extractSource(f.Tag)
		defVal, hasDef := f.Tag.Lookup("default")
		jsonTag, hasJSON := f.Tag.Lookup("json")
		valTag := f.Tag.Get("validate")
		if srcCount > 1 {
			return fmt.Errorf("field %s: multiple source tags (path/query/header)", f.Name)
		}
		if srcCount == 1 && hasJSON && jsonTag != "-" {
			return fmt.Errorf("field %s: path/query/header conflicts with json tag", f.Name)
		}
		if srcCount == 0 && f.Anonymous && f.Type.Kind() == reflect.Struct && !hasJSON {
			if err := walkFields(f.Type, path, pathParams, plan); err != nil {
				return err
			}
			continue
		}

		rules, err := parseValidateRules(valTag)
		if err != nil {
			return fmt.Errorf("field %s: %w", f.Name, err)
		}

		if srcCount == 1 {
			if name == "" {
				return fmt.Errorf("field %s: empty %s tag", f.Name, srcName)
			}
			if src == srcPath && !pathParams[name] {
				return fmt.Errorf("field %s: path param %q not in pattern", f.Name, name)
			}
			step := fieldBinder{
				name: name, canon: textproto.CanonicalMIMEHeaderKey(name),
				source: src, path: path, defaultVal: defVal, hasDefault: hasDef, required: rules.required,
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
				step.assign = assign
				if hasDef {
					if err := assign(reflect.New(f.Type).Elem(), defVal); err != nil {
						return fmt.Errorf("field %s: invalid default %q: %w", f.Name, defVal, err)
					}
				}
			}
			plan.steps = append(plan.steps, step)
			plan.fields = append(plan.fields, FieldMeta{Name: name, Source: srcName, Type: f.Type.String(), Required: rules.required, Default: defVal, Validate: valTag})
			fvs, err := makeFieldValidators(name, f.Type, path, rules, rules.required)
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
		plan.fields = append(plan.fields, FieldMeta{Name: jname, Source: "json", Type: f.Type.String(), Required: rules.required, Default: defVal, Validate: valTag})
		fvs, err := makeFieldValidators(jname, f.Type, path, rules, rules.required)
		if err != nil {
			return err
		}
		plan.vals = append(plan.vals, fvs...)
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
			if err != nil {
				return err
			}
			v.SetInt(int64(d))
			return nil
		}, nil
	}
	switch ft.Kind() {
	case reflect.String:
		return func(v reflect.Value, raw string) error { v.SetString(raw); return nil }, nil
	case reflect.Bool:
		return func(v reflect.Value, raw string) error {
			b, err := strconv.ParseBool(raw)
			if err != nil {
				return err
			}
			v.SetBool(b)
			return nil
		}, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		bits := ft.Bits()
		return func(v reflect.Value, raw string) error {
			n, err := strconv.ParseInt(raw, 10, bits)
			if err != nil {
				return err
			}
			v.SetInt(n)
			return nil
		}, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		bits := ft.Bits()
		return func(v reflect.Value, raw string) error {
			n, err := strconv.ParseUint(raw, 10, bits)
			if err != nil {
				return err
			}
			v.SetUint(n)
			return nil
		}, nil
	case reflect.Float32, reflect.Float64:
		bits := ft.Bits()
		return func(v reflect.Value, raw string) error {
			f, err := strconv.ParseFloat(raw, bits)
			if err != nil {
				return err
			}
			v.SetFloat(f)
			return nil
		}, nil
	default:
		return nil, fmt.Errorf("unsupported bind type %s", ft)
	}
}

func (p *bindPlan) bind(r *http.Request, dst reflect.Value) error {
	if p.reqEmpty {
		return nil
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
			var vs []string
			if st.source == srcQuery {
				vs = qvals[st.name]
			} else {
				vs = r.Header[st.canon]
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
	if p.hasJSONBody && r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0 {
		mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || mt != "application/json" {
			return &statusError{
				status: http.StatusUnsupportedMediaType,
				ce:     contract.NewError(contract.KindInvalidArgument, "UNSUPPORTED_MEDIA_TYPE", "Content-Type must be application/json"),
			}
		}
		dec := json.NewDecoder(r.Body)
		dec.DisallowUnknownFields()
		if err := dec.Decode(dst.Addr().Interface()); err != nil && !errors.Is(err, io.EOF) {
			return jsonDecodeError(err)
		}
		var trailing struct{}
		if err := dec.Decode(&trailing); err != io.EOF {
			return jsonDecodeError(err)
		}
	}
	for _, v := range p.vals {
		v.check(v.field, dst.FieldByIndex(v.path), &violations)
	}
	if len(violations) > 0 {
		return &statusError{
			status: http.StatusUnprocessableEntity,
			ce:     contract.NewError(contract.KindInvalidArgument, "VALIDATION_FAILED", "request validation failed").WithViolations(violations...),
		}
	}
	if p.hasCustomValCtx {
		if err := dst.Addr().Interface().(ValidatorCtx).ValidateWithContext(r.Context()); err != nil {
			return err
		}
	} else if p.hasCustomVal {
		if err := dst.Addr().Interface().(Validator).Validate(); err != nil {
			return err
		}
	}
	return nil
}

func jsonDecodeError(err error) error {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return &statusError{
			status: http.StatusRequestEntityTooLarge,
			ce:     contract.NewError(contract.KindInvalidArgument, "PAYLOAD_TOO_LARGE", "request body too large"),
		}
	}
	return &statusError{
		status: http.StatusBadRequest,
		ce:     contract.NewError(contract.KindInvalidArgument, "INVALID_JSON", "invalid JSON request body").WithCause(err),
	}
}

func jsonFieldName(f reflect.StructField) string {
	tag := f.Tag.Get("json")
	if tag == "-" {
		return "-"
	}
	name, _, _ := strings.Cut(tag, ",")
	if name == "" {
		return f.Name
	}
	return name
}

func extractSource(tag reflect.StructTag) (src bindSource, name, srcName string, count int) {
	if v, ok := tag.Lookup("path"); ok {
		src, name, srcName = srcPath, v, "path"
		count++
	}
	if v, ok := tag.Lookup("query"); ok {
		src, name, srcName = srcQuery, v, "query"
		count++
	}
	if v, ok := tag.Lookup("header"); ok {
		src, name, srcName = srcHeader, v, "header"
		count++
	}
	return src, name, srcName, count
}

func appendIndex(base, idx []int) []int {
	out := slices.Grow(slices.Clone(base), len(idx))
	return append(out, idx...)
}
