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
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
	"unsafe" // ggo:allow GGO009 [startup-verified struct field offset plan]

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

// ggo:allow GGO009 [startup-verified struct field offset plan]
type rawRoot struct{ p unsafe.Pointer }

type offsetStep struct {
	offset   uintptr
	isPtr    bool
	elemType reflect.Type
}

// fieldPath locates a struct field via startup-verified StructField.Offset values.
type fieldPath struct {
	off   uintptr
	steps []offsetStep
}

func (fp fieldPath) appendStep(off uintptr, isPtr bool, elem reflect.Type) fieldPath {
	if len(fp.steps) == 0 && !isPtr {
		return fieldPath{off: fp.off + off}
	}
	if len(fp.steps) == 0 {
		return fieldPath{steps: []offsetStep{{fp.off + off, true, elem}}}
	}
	steps := slices.Clone(fp.steps)
	if last := &steps[len(steps)-1]; !isPtr && !last.isPtr {
		last.offset += off
	} else if isPtr || off != 0 {
		steps = append(steps, offsetStep{off, isPtr, elem})
	}
	return fieldPath{steps: steps}
}

func (fp fieldPath) resolve(root rawRoot, alloc bool) (rawRoot, bool) {
	if len(fp.steps) == 0 {
		// ggo:allow GGO009 [startup-verified struct field offset plan]
		return rawRoot{p: unsafe.Add(root.p, fp.off)}, true
	}
	cur := root.p
	for _, st := range fp.steps {
		// ggo:allow GGO009 [startup-verified struct field offset plan]
		addr := unsafe.Add(cur, st.offset)
		if !st.isPtr {
			cur = addr
			continue
		}
		// ggo:allow GGO009 [startup-verified struct field offset plan]
		pp := (*unsafe.Pointer)(addr)
		if *pp == nil {
			if !alloc {
				return rawRoot{}, false
			}
			// ggo:allow GGO009 [startup-verified struct field offset plan]
			*pp = reflect.New(st.elemType).UnsafePointer()
		}
		cur = *pp
	}
	return rawRoot{p: cur}, true
}

func (fp fieldPath) read(root rawRoot) (rawRoot, bool) { return fp.resolve(root, false) }
func (fp fieldPath) write(root rawRoot) rawRoot        { r, _ := fp.resolve(root, true); return r }

type assignFn func(rawRoot, string) error
type multiFn func(rawRoot, []string) error
type signedT interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64
}
type unsignedT interface {
	~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64
}
type floatT interface{ ~float32 | ~float64 }

type numVal struct {
	i64               int64
	u64               uint64
	f64               float64
	isInt, isU, isFlt bool
}

type scalarOps struct {
	assign  assignFn
	num     func(rawRoot) numVal
	isEmpty func(rawRoot) bool
}

type fieldBinder struct {
	name, canon, defaultVal string
	source                  bindSource
	fp                      fieldPath
	hasDefault              bool
	assign                  assignFn
	multi                   multiFn
}

type bindPlan struct {
	reqEmpty, respEmpty, hasJSONBody, hasMultiQuery bool
	hasCustomVal, hasCustomValCtx                   bool
	untaggedNonJSON, nonJSONKeys, jsonKeys          []string
	steps                                           []fieldBinder
	vals                                            []valueValidator
	fields                                          []FieldMeta
}

type fieldTag struct {
	src                         bindSource
	name, srcName, defVal, vtag string
	hasDef, skip                bool
}

type planBuilder struct {
	plan       *bindPlan
	pathParams map[string]bool
	compiled   map[reflect.Type]*compiledStruct
	active     map[reflect.Type]bool
}

var (
	textUnmarshalerType = reflect.TypeFor[encoding.TextUnmarshaler]()
	durationType        = reflect.TypeFor[time.Duration]()
	emptyType           = reflect.TypeFor[Empty]()
	stringSliceType     = reflect.TypeFor[[]string]()
	validatorType       = reflect.TypeFor[Validator]()
	validatorCtxType    = reflect.TypeFor[ValidatorCtx]()
)

func checkSize[T any](ft reflect.Type) error {
	var z T
	if ft.Size() != unsafe.Sizeof(z) {
		return fmt.Errorf("type %s size %d mismatches expected %d", ft, ft.Size(), unsafe.Sizeof(z))
	}
	return nil
}

func sizeGuard[T, F any](ft reflect.Type, fn F) (F, error) {
	var z F
	if err := checkSize[T](ft); err != nil {
		return z, err
	}
	return fn, nil
}

func readString(r rawRoot) string { return *(*string)(r.p) }

func derefPtr(r rawRoot) (rawRoot, bool) {
	// ggo:allow GGO009 [startup-verified struct field offset plan]
	p := *(*unsafe.Pointer)(r.p)
	return rawRoot{p: p}, p != nil
}

func intOps[T signedT](ft reflect.Type) (scalarOps, error) {
	bits := ft.Bits()
	return sizeGuard[T](ft, scalarOps{
		func(r rawRoot, raw string) error {
			n, err := strconv.ParseInt(raw, 10, bits)
			if err != nil {
				return errors.New("invalid integer")
			}
			*(*T)(r.p) = T(n)
			return nil
		},
		func(r rawRoot) numVal { return numVal{i64: int64(*(*T)(r.p)), isInt: true} },
		func(r rawRoot) bool { return *(*T)(r.p) == 0 },
	})
}

func uintOps[T unsignedT](ft reflect.Type) (scalarOps, error) {
	bits := ft.Bits()
	return sizeGuard[T](ft, scalarOps{
		func(r rawRoot, raw string) error {
			n, err := strconv.ParseUint(raw, 10, bits)
			if err != nil {
				return errors.New("invalid unsigned integer")
			}
			*(*T)(r.p) = T(n)
			return nil
		},
		func(r rawRoot) numVal { return numVal{u64: uint64(*(*T)(r.p)), isU: true} },
		func(r rawRoot) bool { return *(*T)(r.p) == 0 },
	})
}

func fltOps[T floatT](ft reflect.Type) (scalarOps, error) {
	bits := ft.Bits()
	empty := func(r rawRoot) bool { return math.Float64bits(float64(*(*T)(r.p))) == 0 }
	if bits == 32 {
		empty = func(r rawRoot) bool { return math.Float32bits(float32(*(*T)(r.p))) == 0 }
	}
	return sizeGuard[T](ft, scalarOps{
		func(r rawRoot, raw string) error {
			f, err := strconv.ParseFloat(raw, bits)
			if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
				return errors.New("invalid finite float")
			}
			*(*T)(r.p) = T(f)
			return nil
		},
		func(r rawRoot) numVal { return numVal{f64: float64(*(*T)(r.p)), isFlt: true} },
		empty,
	})
}

func lookupNum(ft reflect.Type) (scalarOps, error) {
	fn := map[reflect.Kind]func(reflect.Type) (scalarOps, error){
		reflect.Int: intOps[int], reflect.Int8: intOps[int8],
		reflect.Int16: intOps[int16], reflect.Int32: intOps[int32], reflect.Int64: intOps[int64],
		reflect.Uint: uintOps[uint], reflect.Uint8: uintOps[uint8],
		reflect.Uint16: uintOps[uint16], reflect.Uint32: uintOps[uint32], reflect.Uint64: uintOps[uint64],
		reflect.Float32: fltOps[float32], reflect.Float64: fltOps[float64],
	}[ft.Kind()]
	if fn == nil {
		return scalarOps{}, fmt.Errorf("expected numeric kind, got %s", ft)
	}
	return fn(ft)
}

func makeIsEmpty(ft reflect.Type, emptyStrPtr bool) (func(rawRoot) bool, error) {
	switch ft.Kind() {
	case reflect.Pointer:
		if emptyStrPtr && ft.Elem().Kind() == reflect.String {
			return sizeGuard[string](ft.Elem(), func(r rawRoot) bool {
				p, ok := derefPtr(r)
				return !ok || *(*string)(p.p) == ""
			})
		}
		return func(r rawRoot) bool { _, ok := derefPtr(r); return !ok }, nil
	case reflect.String:
		return sizeGuard[string](ft, func(r rawRoot) bool { return *(*string)(r.p) == "" })
	case reflect.Bool:
		return sizeGuard[bool](ft, func(r rawRoot) bool { return !*(*bool)(r.p) })
	case reflect.Slice, reflect.Map:
		if ft == stringSliceType {
			return sizeGuard[[]string](ft, func(r rawRoot) bool { return len(*(*[]string)(r.p)) == 0 })
		}
		return func(r rawRoot) bool { return reflect.NewAt(ft, r.p).Elem().Len() == 0 }, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		ops, err := lookupNum(ft)
		return ops.isEmpty, err
	default:
		return func(r rawRoot) bool { return reflect.NewAt(ft, r.p).Elem().IsZero() }, nil
	}
}

func makeLenGetter(ft reflect.Type) (func(rawRoot) int, error) {
	if ft == stringSliceType {
		return sizeGuard[[]string](ft, func(r rawRoot) int { return len(*(*[]string)(r.p)) })
	}
	if ft.Kind() == reflect.Array {
		n := ft.Len()
		return func(rawRoot) int { return n }, nil
	}
	return func(r rawRoot) int { return reflect.NewAt(ft, r.p).Elem().Len() }, nil
}

func makeDiveCaller(ft reflect.Type, elemFn valFn) (valFn, error) {
	if ft == stringSliceType {
		return sizeGuard[[]string](ft, func(ctx context.Context, name string, r rawRoot, vs viols) (viols, error) {
			ss, err := *(*[]string)(r.p), error(nil)
			for i := range ss {
				// ggo:allow GGO009 [startup-verified struct field offset plan]
				er := rawRoot{p: unsafe.Pointer(&ss[i])}
				if vs, err = elemFn(ctx, fmt.Sprintf("%s[%d]", name, i), er, vs); err != nil {
					return nil, err
				}
			}
			return vs, nil
		})
	}
	return func(ctx context.Context, name string, r rawRoot, vs viols) (viols, error) {
		rv, err := reflect.NewAt(ft, r.p).Elem(), error(nil)
		for i := range rv.Len() {
			// ggo:allow GGO009 [startup-verified struct field offset plan]
			er := rawRoot{p: rv.Index(i).Addr().UnsafePointer()}
			if vs, err = elemFn(ctx, fmt.Sprintf("%s[%d]", name, i), er, vs); err != nil {
				return nil, err
			}
		}
		return vs, nil
	}, nil
}

func makeCustomCaller(base reflect.Type, hasVal, hasValCtx bool) valFn {
	if !hasVal && !hasValCtx {
		return nil
	}
	return func(ctx context.Context, f string, r rawRoot, vs viols) (viols, error) {
		inst, perr := reflect.NewAt(base, r.p).Interface(), error(nil)
		run := func(err error, fromCtx bool) bool {
			if err != nil {
				vs, perr = appendCustomViolation(f, err, fromCtx, vs)
			}
			return perr == nil
		}
		if hasVal && !run(inst.(Validator).Validate(), false) {
			return nil, perr
		}
		if hasValCtx && !run(inst.(ValidatorCtx).ValidateWithContext(ctx), true) {
			return nil, perr
		}
		return vs, nil
	}
}

func evalVals(
	ctx context.Context, pfx string, root rawRoot, vals []valueValidator, skip map[string]bool, vs viols,
) (viols, error) {
	for _, v := range vals {
		if skip[v.field] {
			continue
		}
		name := v.field
		if pfx != "" {
			name = pfx + "." + v.field
		}
		fr, ok := v.fp.read(root)
		if !ok {
			if v.required {
				vs = append(vs, reqViolation(name))
			}
			continue
		}
		var err error
		if vs, err = v.check(ctx, name, fr, vs); err != nil {
			return nil, err
		}
	}
	return vs, nil
}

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
			if name := strings.TrimSuffix(seg[1:len(seg)-1], "..."); name != "" && name != "$" {
				pathParams[name] = true
			}
		}
	}
	b := &planBuilder{plan, pathParams, map[reflect.Type]*compiledStruct{}, map[reflect.Type]bool{}}
	if err := b.walkStruct(reqType, fieldPath{}, plan, &plan.vals); err != nil {
		return nil, err
	}
	if plan.hasJSONBody && len(plan.untaggedNonJSON) > 0 {
		return nil, fmt.Errorf(`field %s: mixes path/query/header with JSON body; add json:"-" tag`, plan.untaggedNonJSON[0])
	}
	for _, jk := range plan.jsonKeys {
		if slices.ContainsFunc(plan.nonJSONKeys, func(nk string) bool { return strings.EqualFold(jk, nk) }) {
			return nil, fmt.Errorf("json field %q conflicts with path/query/header field", jk)
		}
	}
	pt := reflect.PointerTo(reqType)
	plan.hasCustomVal, plan.hasCustomValCtx = pt.Implements(validatorType), pt.Implements(validatorCtxType)
	return plan, nil
}

func (b *planBuilder) walkStruct(t reflect.Type, prefix fieldPath, plan *bindPlan, vals *[]valueValidator) error {
	if b.active[t] {
		return nil
	}
	b.active[t] = true
	defer delete(b.active, t)
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		src, name, srcName, count := extractSource(f.Tag)
		defVal, hasDef := f.Tag.Lookup("default")
		jsonTag, hasJSON := f.Tag.Lookup("json")
		vtag := f.Tag.Get("validate")
		if plan == nil && count > 0 {
			return fmt.Errorf("field %s: %s tag is not allowed in nested struct", f.Name, srcName)
		}
		if plan != nil && (count > 1 || (count == 1 && hasJSON && jsonTag != "-")) {
			return fmt.Errorf("field %s: conflicting source/json tags", f.Name)
		}
		base, isPtr := unwrapPtr(f.Type)
		emb := f.Anonymous && base.Kind() == reflect.Struct && !reflect.PointerTo(base).Implements(textUnmarshalerType)
		if (plan == nil || count == 0) && emb && !hasJSON {
			if err := b.walkStruct(base, prefix.appendStep(f.Offset, isPtr, base), plan, vals); err != nil {
				return err
			}
			continue
		}
		fp := prefix.appendStep(f.Offset, false, nil)
		pv, err := parseValidateRules(vtag)
		if err != nil {
			return fmt.Errorf("field %s: %w", f.Name, err)
		}
		if plan != nil && count == 1 {
			ft := fieldTag{src, name, srcName, defVal, vtag, hasDef, hasJSON && jsonTag == "-"}
			if !ft.skip {
				plan.untaggedNonJSON = append(plan.untaggedNonJSON, f.Name)
			}
			if err := b.addStep(f, ft, fp, pv, vals); err != nil {
				return err
			}
			continue
		}
		jname, skip := jsonFieldName(f)
		if skip {
			continue
		}
		if hasDef {
			return fmt.Errorf("field %s: default tag is only supported on path/query/header fields", f.Name)
		}
		if plan != nil {
			plan.hasJSONBody, plan.jsonKeys = true, append(plan.jsonKeys, jname)
			plan.fields = append(plan.fields, FieldMeta{jname, "json", f.Type.String(), "", vtag, pv.pre.required})
		}
		if err := b.appendVals(jname, f.Type, fp, pv, vals); err != nil {
			return err
		}
		if nfn, err := b.compileNestedStruct(f.Type); err != nil {
			return err
		} else if nfn != nil {
			*vals = append(*vals, valueValidator{field: jname, fp: fp, check: nfn})
		}
	}
	return nil
}

type vlist = []valueValidator

func (b *planBuilder) appendVals(n string, ft reflect.Type, fp fieldPath, pv parsedValidate, vs *vlist) error {
	fvs, err := b.fieldVals(n, ft, fp, pv)
	if err != nil {
		return err
	}
	*vs = append(*vs, fvs...)
	return nil
}

func (b *planBuilder) addStep(f reflect.StructField, t fieldTag, fp fieldPath, pv parsedValidate, vs *vlist) error {
	if t.name == "" || (t.src == srcPath && !b.pathParams[t.name]) {
		return fmt.Errorf("field %s: invalid %s tag %q", f.Name, t.srcName, t.name)
	}
	pl := b.plan
	if !t.skip {
		pl.nonJSONKeys = append(pl.nonJSONKeys, f.Name)
	}
	pl.nonJSONKeys = append(pl.nonJSONKeys, t.name)
	step := fieldBinder{name: t.name, canon: textproto.CanonicalMIMEHeaderKey(t.name),
		source: t.src, fp: fp, defaultVal: t.defVal, hasDefault: t.hasDef}
	if f.Type == stringSliceType && t.src != srcPath {
		if t.hasDef {
			return fmt.Errorf("field %s: default tag unsupported for []string", f.Name)
		}
		if err := checkSize[[]string](f.Type); err != nil {
			return fmt.Errorf("field %s: %w", f.Name, err)
		}
		pl.hasMultiQuery = pl.hasMultiQuery || t.src == srcQuery
		step.multi = func(r rawRoot, raw []string) error {
			cp := make([]string, len(raw))
			for i, s := range raw {
				if !utf8.ValidString(s) {
					return errors.New("invalid UTF-8")
				}
				cp[i] = s
			}
			*(*[]string)(r.p) = cp
			return nil
		}
	} else {
		assign, err := makeAssign(f.Type)
		if err != nil {
			return fmt.Errorf("field %s: %w", f.Name, err)
		}
		if t.hasDef {
			tmp := reflect.New(f.Type)
			// ggo:allow GGO009 [startup-verified struct field offset plan]
			err := assign(rawRoot{p: tmp.UnsafePointer()}, t.defVal)
			runtime.KeepAlive(tmp)
			if err != nil {
				return fmt.Errorf("field %s: invalid default %q: %w", f.Name, t.defVal, err)
			}
		}
		step.assign = assign
	}
	pl.steps = append(pl.steps, step)
	pl.fields = append(pl.fields, FieldMeta{t.name, t.srcName, f.Type.String(), t.defVal, t.vtag, pv.pre.required})
	return b.appendVals(t.name, f.Type, fp, pv, vs)
}

func makeAssign(ft reflect.Type) (assignFn, error) {
	if ft.Kind() == reflect.Pointer {
		ea, err := makeAssign(ft.Elem())
		if err != nil {
			return nil, err
		}
		return func(r rawRoot, raw string) error {
			nv := reflect.New(ft.Elem())
			// ggo:allow GGO009 [startup-verified struct field offset plan]
			if err := ea(rawRoot{p: nv.UnsafePointer()}, raw); err != nil {
				return err
			}
			// ggo:allow GGO009 [startup-verified struct field offset plan]
			*(*unsafe.Pointer)(r.p) = nv.UnsafePointer()
			return nil
		}, nil
	}
	if reflect.PointerTo(ft).Implements(textUnmarshalerType) {
		return func(r rawRoot, raw string) error {
			if reflect.NewAt(ft, r.p).Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(raw)) != nil {
				return errors.New("invalid value")
			}
			return nil
		}, nil
	}
	if ft == durationType {
		return sizeGuard[int64](ft, func(r rawRoot, raw string) error {
			d, err := time.ParseDuration(raw)
			if err != nil {
				return errors.New("invalid duration")
			}
			*(*int64)(r.p) = int64(d)
			return nil
		})
	}
	switch ft.Kind() {
	case reflect.String:
		return sizeGuard[string](ft, func(r rawRoot, raw string) error {
			if !utf8.ValidString(raw) {
				return errors.New("invalid UTF-8")
			}
			*(*string)(r.p) = raw
			return nil
		})
	case reflect.Bool:
		return sizeGuard[bool](ft, func(r rawRoot, raw string) error {
			b, err := strconv.ParseBool(raw)
			if err != nil {
				return errors.New("invalid boolean")
			}
			*(*bool)(r.p) = b
			return nil
		})
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		ops, err := lookupNum(ft)
		return ops.assign, err
	default:
		return nil, fmt.Errorf("unsupported bind type %s", ft)
	}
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

func validationErr(vs viols) error {
	ce := contract.NewError(contract.KindInvalidArgument, "VALIDATION_FAILED", "request validation failed")
	return &statusError{http.StatusUnprocessableEntity, ce.WithViolations(vs...)}
}

func checkJSONContentType(r *http.Request) error {
	if ct := r.Header.Get("Content-Type"); ct != "application/json" {
		if mt, _, err := mime.ParseMediaType(ct); err != nil || mt != "application/json" {
			return statusErr(415, "UNSUPPORTED_MEDIA_TYPE", "Content-Type must be application/json", nil)
		}
	}
	return nil
}

func (p *bindPlan) decodeJSON(r *http.Request, dst any) error {
	if err := checkJSONContentType(r); err != nil {
		return err
	}
	var src io.Reader = r.Body
	var cr *countReader
	if r.ContentLength < 0 {
		cr = &countReader{r: r.Body}
		src = cr
	}
	dec := json.NewDecoder(src)
	dec.DisallowUnknownFields()
	jsonErr := func(err error) error {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return statusErr(413, "PAYLOAD_TOO_LARGE", "request body too large", nil)
		}
		return statusErr(400, "INVALID_JSON", "invalid JSON request body", err)
	}
	if err := dec.Decode(dst); errors.Is(err, io.EOF) {
		if r.ContentLength > 0 || (cr != nil && cr.n > 0) {
			return statusErr(400, "INVALID_JSON", "invalid JSON request body", io.ErrUnexpectedEOF)
		}
		return nil
	} else if err != nil {
		return jsonErr(err)
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return jsonErr(err)
	}
	return nil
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
		if strings.ContainsAny(key, "%+") {
			var err error
			if key, err = url.QueryUnescape(key); err != nil {
				continue
			}
		}
		if key != name {
			continue
		}
		if strings.ContainsAny(val, "%+") {
			u, err := url.QueryUnescape(val)
			return u, err == nil
		}
		return val, true
	}
	return "", false
}

func bindReq[Req any](ctx context.Context, p *bindPlan, r *http.Request, dst *Req) error {
	if p.reqEmpty {
		return nil
	}
	if p.hasJSONBody {
		empty, m := r.Body == nil || r.Body == http.NoBody || r.ContentLength == 0, r.Method
		if !empty {
			if err := p.decodeJSON(r, dst); err != nil {
				return err
			}
		} else if r.Header.Get("Content-Type") != "" || m == "POST" || m == "PUT" || m == "PATCH" {
			if err := checkJSONContentType(r); err != nil {
				return err
			}
		}
	}
	// ggo:allow GGO009 [startup-verified struct field offset plan]
	err := p.bind(ctx, r, rawRoot{p: unsafe.Pointer(dst)})
	runtime.KeepAlive(dst)
	if err != nil {
		return err
	}
	if p.hasCustomVal {
		if err := any(dst).(Validator).Validate(); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return err
			}
			if ce, ok := errors.AsType[*contract.Error](err); ok && ce != nil {
				return err
			}
			return validationErr(viols{{Rule: "custom", Message: err.Error()}})
		}
	}
	if p.hasCustomValCtx {
		return any(dst).(ValidatorCtx).ValidateWithContext(ctx)
	}
	return nil
}

func (p *bindPlan) bind(ctx context.Context, r *http.Request, root rawRoot) error {
	var violations viols
	var failed map[string]bool
	recErr := func(f string, err error) {
		if failed == nil {
			failed = make(map[string]bool)
		}
		failed[f] = true
		violations = append(violations, contract.FieldViolation{Field: f, Rule: "type", Message: err.Error()})
	}
	var qvals url.Values
	if p.hasMultiQuery {
		qvals = r.URL.Query()
	}
	for i := range p.steps {
		st, raw, ok := &p.steps[i], "", false
		if st.multi != nil {
			vs := r.Header[st.canon]
			if st.source == srcQuery {
				vs = qvals[st.name]
			}
			if len(vs) > 0 {
				if err := st.multi(st.fp.write(root), vs); err != nil {
					recErr(st.name, err)
				}
			}
			continue
		}
		switch st.source {
		case srcPath:
			raw, ok = r.PathValue(st.name), r.PathValue(st.name) != ""
		case srcQuery:
			if qvals != nil {
				if vs := qvals[st.name]; len(vs) > 0 {
					raw, ok = vs[0], true
				}
			} else {
				raw, ok = queryParam(r.URL.RawQuery, st.name)
			}
		case srcHeader:
			if vs := r.Header[st.canon]; len(vs) > 0 {
				raw, ok = vs[0], true
			}
		}
		if !ok && st.hasDefault {
			raw, ok = st.defaultVal, true
		}
		if ok {
			if err := st.assign(st.fp.write(root), raw); err != nil {
				recErr(st.name, err)
			}
		}
	}
	var err error
	if violations, err = evalVals(ctx, "", root, p.vals, failed, violations); err != nil {
		return err
	}
	if len(violations) > 0 {
		return validationErr(violations)
	}
	return nil
}

func extractSource(tag reflect.StructTag) (src bindSource, name, srcName string, count int) {
	for _, s := range [3]struct {
		k string
		s bindSource
	}{{"path", srcPath}, {"query", srcQuery}, {"header", srcHeader}} {
		if v, ok := tag.Lookup(s.k); ok {
			src, name, srcName, count = s.s, v, s.k, count+1
		}
	}
	return
}

func jsonFieldName(f reflect.StructField) (string, bool) {
	if tag := f.Tag.Get("json"); tag == "-" {
		return "", true
	} else if n, _, _ := strings.Cut(tag, ","); n != "" {
		return n, false
	}
	return f.Name, false
}
