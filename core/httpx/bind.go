package httpx

import (
	"context"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"mime"
	"net/http"
	"net/textproto"
	"net/url"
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
	reqEmpty, respEmpty                            bool
	hasJSONBody, hasMultiQuery                     bool
	hasCustomVal, hasCustomValCtx, hasNestedCustom bool
	untaggedNonJSON                                []string
	nonJSONKeys                                    []string
	jsonKeys                                       []string
	steps                                          []fieldBinder
	vals                                           []valueValidator
	fields                                         []FieldMeta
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
	compiled := map[reflect.Type]*compiledStruct{}
	active := map[reflect.Type]bool{}
	if err := walkStruct(reqType, nil, pathParams, plan, &plan.vals, compiled, active); err != nil {
		return nil, err
	}
	if plan.hasJSONBody && len(plan.untaggedNonJSON) > 0 {
		return nil, fmt.Errorf("field %s: mixes path/query/header with JSON body; add json:\"-\" tag", plan.untaggedNonJSON[0])
	}
	for _, jk := range plan.jsonKeys {
		if slices.ContainsFunc(plan.nonJSONKeys, func(nk string) bool { return strings.EqualFold(jk, nk) }) {
			return nil, fmt.Errorf("json field %q conflicts with path/query/header field", jk)
		}
	}
	for _, cs := range compiled {
		if cs.hasCustomVal || cs.hasCustomValCtx {
			plan.hasNestedCustom = true
			break
		}
	}
	pt := reflect.PointerTo(reqType)
	plan.hasCustomVal, plan.hasCustomValCtx = pt.Implements(validatorType), pt.Implements(validatorCtxType)
	return plan, nil
}

// walkStruct performs a single-pass traversal producing bind steps, validators,
// and FieldMeta when plan != nil, or validators only for nested structs.
func walkStruct(t reflect.Type, prefix []int, pathParams map[string]bool, plan *bindPlan, vals *[]valueValidator, compiled map[reflect.Type]*compiledStruct, active map[reflect.Type]bool) error {
	if active[t] {
		return nil
	}
	active[t] = true
	defer delete(active, t)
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
		if plan != nil && (count > 1 || (count == 1 && hasJSON && jsonTag != "-")) {
			return fmt.Errorf("field %s: conflicting source/json tags", f.Name)
		}
		isEmbeddedStruct := f.Anonymous && f.Type.Kind() == reflect.Struct &&
			!reflect.PointerTo(f.Type).Implements(textUnmarshalerType)
		if (plan == nil || count == 0) && isEmbeddedStruct && !hasJSON {
			if err := walkStruct(f.Type, path, pathParams, plan, vals, compiled, active); err != nil {
				return err
			}
			continue
		}
		pv, err := parseValidateRules(valTag)
		if err != nil {
			return fmt.Errorf("field %s: %w", f.Name, err)
		}
		if plan != nil && count == 1 {
			skipJSON := hasJSON && jsonTag == "-"
			if !skipJSON {
				plan.untaggedNonJSON = append(plan.untaggedNonJSON, f.Name)
			}
			if err := addBoundStep(f, src, name, srcName, path, defVal, hasDef, valTag, skipJSON, pv, pathParams, plan, vals, compiled); err != nil {
				return err
			}
			continue
		}
		jname, skip := jsonFieldName(f)
		if plan != nil && skip {
			continue
		}
		if skip {
			jname = f.Name
		}
		if plan != nil {
			plan.hasJSONBody = true
			plan.jsonKeys = append(plan.jsonKeys, jname)
			plan.fields = append(plan.fields, FieldMeta{jname, "json", f.Type.String(), defVal, valTag, pv.pre.required})
		}
		fvs, err := makeFieldValidators(jname, f.Type, path, pv, compiled)
		if err != nil {
			return err
		}
		*vals = append(*vals, fvs...)
		if nfn, err := compileNestedStruct(f.Type, compiled); err != nil {
			return err
		} else if nfn != nil {
			*vals = append(*vals, valueValidator{jname, path, nfn})
		}
	}
	return nil
}

func addBoundStep(f reflect.StructField, src bindSource, name, srcName string, path []int, defVal string, hasDef bool, valTag string, skipJSON bool, pv parsedValidate, pathParams map[string]bool, plan *bindPlan, vals *[]valueValidator, compiled map[reflect.Type]*compiledStruct) error {
	if name == "" || (src == srcPath && !pathParams[name]) {
		return fmt.Errorf("field %s: invalid %s tag %q", f.Name, srcName, name)
	}
	if !skipJSON {
		plan.nonJSONKeys = append(plan.nonJSONKeys, f.Name)
	}
	plan.nonJSONKeys = append(plan.nonJSONKeys, name)
	step := fieldBinder{name: name, canon: textproto.CanonicalMIMEHeaderKey(name), source: src, path: path, defaultVal: defVal, hasDefault: hasDef, required: pv.pre.required}
	if f.Type == reflect.TypeFor[[]string]() && src != srcPath {
		if hasDef {
			return fmt.Errorf("field %s: default tag unsupported for []string", f.Name)
		}
		if src == srcQuery {
			plan.hasMultiQuery = true
		}
		step.multi = func(v reflect.Value, raw []string) error { v.Set(reflect.ValueOf(slices.Clone(raw))); return nil }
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
	fvs, err := makeFieldValidators(name, f.Type, path, pv, compiled)
	if err != nil {
		return err
	}
	*vals = append(*vals, fvs...)
	return nil
}

func makeAssign(ft reflect.Type) (func(reflect.Value, string) error, error) {
	if ft.Kind() == reflect.Pointer {
		ea, err := makeAssign(ft.Elem())
		if err != nil {
			return nil, err
		}
		return func(v reflect.Value, raw string) error {
			nv := reflect.New(ft.Elem())
			if err := ea(nv.Elem(), raw); err != nil {
				return err
			}
			v.Set(nv)
			return nil
		}, nil
	}
	if reflect.PointerTo(ft).Implements(textUnmarshalerType) {
		return func(v reflect.Value, raw string) error {
			if err := v.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(raw)); err != nil {
				return errors.New("invalid value")
			}
			return nil
		}, nil
	}
	if ft == durationType {
		return func(v reflect.Value, raw string) error {
			d, err := time.ParseDuration(raw)
			if err != nil {
				return errors.New("invalid duration")
			}
			v.SetInt(int64(d))
			return nil
		}, nil
	}
	kind := ft.Kind()
	bits := 0
	switch kind {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		bits = ft.Bits()
	case reflect.String, reflect.Bool:
	default:
		return nil, fmt.Errorf("unsupported bind type %s", ft)
	}
	return func(v reflect.Value, raw string) error {
		switch kind {
		case reflect.String:
			v.SetString(raw)
			return nil
		case reflect.Bool:
			b, err := strconv.ParseBool(raw)
			if err != nil {
				return errors.New("invalid boolean")
			}
			v.SetBool(b)
			return nil
		case reflect.Float32, reflect.Float64:
			f, err := strconv.ParseFloat(raw, bits)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				return errors.New("invalid finite float")
			}
			v.SetFloat(f)
			return nil
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
			n, err := strconv.ParseUint(raw, 10, bits)
			if err != nil {
				return errors.New("invalid unsigned integer")
			}
			v.SetUint(n)
			return nil
		default:
			n, err := strconv.ParseInt(raw, 10, bits)
			if err != nil {
				return errors.New("invalid integer")
			}
			v.SetInt(n)
			return nil
		}
	}, nil
}

type countReader struct {
	r io.Reader
	n int64
}

func (c *countReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

func statusErr(status int, code, msg string, cause error) error {
	return &statusError{status, contract.NewError(contract.KindInvalidArgument, code, msg).WithCause(cause)}
}

func decodeOne(dec *json.Decoder, dst any, contentLength int64, cr *countReader) error {
	if err := dec.Decode(dst); errors.Is(err, io.EOF) {
		if contentLength > 0 || (cr != nil && cr.n > 0) {
			return statusErr(http.StatusBadRequest, "INVALID_JSON", "invalid JSON request body", io.ErrUnexpectedEOF)
		}
		return nil
	} else if err != nil {
		return jsonDecodeError(err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return jsonDecodeError(err)
	}
	return nil
}

func (p *bindPlan) decodeJSON(r *http.Request, dst reflect.Value) error {
	if ct := r.Header.Get("Content-Type"); ct != "application/json" {
		if mt, _, err := mime.ParseMediaType(ct); err != nil || mt != "application/json" {
			return statusErr(http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE", "Content-Type must be application/json", nil)
		}
	}
	var src io.Reader = r.Body
	var cr *countReader
	if r.ContentLength < 0 {
		cr = &countReader{r: r.Body}
		src = cr
	}
	dec := json.NewDecoder(src)
	dec.DisallowUnknownFields()
	return decodeOne(dec, dst.Addr().Interface(), r.ContentLength, cr)
}

func queryParam(rawQuery, name string) (string, bool) {
	for rawQuery != "" {
		pair := rawQuery
		if i := strings.IndexByte(rawQuery, '&'); i >= 0 {
			pair, rawQuery = rawQuery[:i], rawQuery[i+1:]
		} else {
			rawQuery = ""
		}
		if pair == "" || strings.IndexByte(pair, ';') >= 0 {
			continue
		}
		key, val, _ := strings.Cut(pair, "=")
		if strings.IndexByte(key, '%') >= 0 || strings.IndexByte(key, '+') >= 0 {
			var err error
			if key, err = url.QueryUnescape(key); err != nil {
				continue
			}
		}
		if key != name {
			continue
		}
		if strings.IndexByte(val, '%') >= 0 || strings.IndexByte(val, '+') >= 0 {
			u, err := url.QueryUnescape(val)
			if err != nil {
				return "", false
			}
			return u, true
		}
		return val, true
	}
	return "", false
}

func (p *bindPlan) bind(ctx context.Context, r *http.Request, dst reflect.Value) error {
	if p.reqEmpty {
		return nil
	}
	if p.hasJSONBody && r.Body != nil && r.Body != http.NoBody && r.ContentLength != 0 {
		if err := p.decodeJSON(r, dst); err != nil {
			return err
		}
	}
	var violations []contract.FieldViolation
	var failed map[string]bool
	var qvals url.Values
	if p.hasMultiQuery {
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
		var present bool
		switch st.source {
		case srcPath:
			raw = r.PathValue(st.name)
			present = raw != ""
		case srcQuery:
			if qvals != nil {
				if vs, ok := qvals[st.name]; ok && len(vs) > 0 {
					raw, present = vs[0], true
				}
			} else {
				raw, present = queryParam(r.URL.RawQuery, st.name)
			}
		case srcHeader:
			if vs, ok := r.Header[st.canon]; ok && len(vs) > 0 {
				raw, present = vs[0], true
			}
		}
		if !present && st.hasDefault {
			raw, present = st.defaultVal, true
		}
		if present {
			if err := st.assign(fv, raw); err != nil {
				if failed == nil {
					failed = make(map[string]bool)
				}
				failed[st.name] = true
				violations = append(violations, contract.FieldViolation{Field: st.name, Rule: "type", Message: err.Error()})
			}
		}
	}
	for _, v := range p.vals {
		if failed[v.field] {
			continue
		}
		violations = v.check(ctx, v.field, dst.FieldByIndex(v.path), violations)
	}
	if len(violations) > 0 {
		return &statusError{http.StatusUnprocessableEntity, contract.NewError(contract.KindInvalidArgument, "VALIDATION_FAILED", "request validation failed").WithViolations(violations...)}
	}
	if p.hasCustomVal {
		if err := dst.Addr().Interface().(Validator).Validate(); err != nil {
			return err
		}
	}
	if p.hasCustomValCtx {
		return dst.Addr().Interface().(ValidatorCtx).ValidateWithContext(ctx)
	}
	return nil
}

func jsonDecodeError(err error) error {
	var mbe *http.MaxBytesError
	if errors.As(err, &mbe) {
		return statusErr(http.StatusRequestEntityTooLarge, "PAYLOAD_TOO_LARGE", "request body too large", nil)
	}
	return statusErr(http.StatusBadRequest, "INVALID_JSON", "invalid JSON request body", err)
}

func extractSource(tag reflect.StructTag) (src bindSource, name, srcName string, count int) {
	if v, ok := tag.Lookup("path"); ok {
		src, name, srcName, count = srcPath, v, "path", count+1
	}
	if v, ok := tag.Lookup("query"); ok {
		src, name, srcName, count = srcQuery, v, "query", count+1
	}
	if v, ok := tag.Lookup("header"); ok {
		src, name, srcName, count = srcHeader, v, "header", count+1
	}
	return
}

func jsonFieldName(f reflect.StructField) (name string, skip bool) {
	tag := f.Tag.Get("json")
	if tag == "-" {
		return "", true
	}
	if n, _, _ := strings.Cut(tag, ","); n != "" {
		return n, false
	}
	return f.Name, false
}

func appendIndex(base, idx []int) []int {
	return append(slices.Grow(slices.Clone(base), len(idx)), idx...)
}
