package core

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/textproto"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"
	"unsafe"
)

// bindPlan 是启动期一次性编译的绑定/校验计划（docs/design/01 §3）：
// 启动期用 reflect 解析 struct tag 并物化 assign 闭包，热路径零反射。
type bindPlan struct {
	respEmpty   bool // Resp 为 Empty：默认 204
	reqEmpty    bool // Req 为 Empty：跳过绑定与校验
	hasJSONBody bool

	reqType    string
	respType   string
	reqSchema  map[string]any
	respSchema map[string]any

	steps []fieldBinder
	vals  []valueValidator

	hasQuery        bool // 存在 query 绑定字段：bind 期才解析查询串（热路径零成本跳过）
	hasMultiQuery   bool // query 含 []string（multi）字段：需整表 ParseQuery，否则单值零分配扫描
	hasCustomVal    bool // *Req 实现 Validate() error
	hasCustomValCtx bool // *Req 实现 ValidateWithContext(context.Context) error
}

// fieldBinder 描述单字段绑定：读 source 原始值 → required → assign 写入字段偏移。
type fieldBinder struct {
	name       string // path/query/header 参数名
	canon      string // header 规范名（启动期固化，serve 期直接 map 查找）
	jsonField  string
	source     bindSource
	defaultVal string
	hasDefault bool
	required   bool
	typ        reflect.Type // 字段类型（OpenAPI parameters 推导用）
	// requiredCheck 编译期固化的非零判断；required 且绑定源非 JSON 时使用。
	requiredCheck func(ptr unsafe.Pointer) bool
	// assign 把解析后的原始字符串写入字段偏移；启动期固化的类型闭包。
	assign func(ptr unsafe.Pointer, raw string) error
	// multi 处理重复参数（[]string）；仅 query/header 支持。
	multi  func(ptr unsafe.Pointer, raw []string) error
	offset uintptr
}

type bindSource uint8

const (
	srcJSON bindSource = iota
	srcPath
	srcQuery
	srcHeader
	srcDefault
)

// valueValidator 是启动期固化的单字段校验闭包。
type valueValidator struct {
	field  string
	offset uintptr
	check  func(ptr unsafe.Pointer) (ok bool, rule, detail string)
}

// unsafePointerOf 把 *T 转 unsafe.Pointer（泛型闭包内的唯一转换点）。
func unsafePointerOf[T any](p *T) unsafe.Pointer {
	return unsafe.Pointer(p)
}

// compileBindPlan 解析请求结构体并产出计划；不合法声明立即报错（启动期 fail-fast）。
// pattern 用于交叉校验 path tag 与路由参数的一致性。
func compileBindPlan(reqType reflect.Type, pattern string) (*bindPlan, error) {
	plan := &bindPlan{reqType: reqType.String()}
	if reqType == reflect.TypeOf(Empty{}) {
		plan.reqEmpty = true
		return plan, nil
	}
	if reqType.Kind() != reflect.Struct {
		return nil, fmt.Errorf("request type %s must be a struct (got %s)", reqType, reqType.Kind())
	}
	pathParams := map[string]bool{}
	for _, seg := range splitSegments(pattern) {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			name := strings.TrimSuffix(strings.TrimPrefix(seg, "{"), "}")
			name = strings.TrimSuffix(name, "...")
			if name == "" {
				return nil, fmt.Errorf("pattern %q contains an unnamed path parameter", pattern)
			}
			pathParams[name] = true
		}
	}
	if err := walkFields(reqType, pattern, pathParams, &plan.steps, &plan.vals, 0); err != nil {
		return nil, err
	}
	plan.hasJSONBody = reqHasJSONField(reqType)
	for _, s := range plan.steps {
		if s.source == srcQuery {
			plan.hasQuery = true
			if s.multi != nil {
				plan.hasMultiQuery = true
			}
		}
	}
	pt := reflect.PointerTo(reqType)
	if m, ok := pt.MethodByName("Validate"); ok && isValidSig(m.Type, false) {
		plan.hasCustomVal = true
	}
	if m, ok := pt.MethodByName("ValidateWithContext"); ok && isValidSig(m.Type, true) {
		plan.hasCustomValCtx = true
	}
	return plan, nil
}

// isValidSig 校验自定义校验方法签名：入参 (无 | ctx)，出参 error。
func isValidSig(mt reflect.Type, withCtx bool) bool {
	if mt.NumOut() != 1 || mt.Out(0) != reflect.TypeOf((*error)(nil)).Elem() {
		return false
	}
	if withCtx {
		return mt.NumIn() == 2 && mt.In(1) == reflect.TypeOf((*context.Context)(nil)).Elem()
	}
	return mt.NumIn() == 1
}

// walkFields 递归展开字段（嵌套 struct 扁平化），base 累加字段偏移。
func walkFields(t reflect.Type, pattern string, pathParams map[string]bool, steps *[]fieldBinder, vals *[]valueValidator, base uintptr) error {
	emptyT := reflect.TypeOf(Empty{})
	timeT := reflect.TypeOf(time.Time{})
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		// 匿名嵌入字段（类型名可为小写，f.IsExported()==false）必须继续下探——
		// 其导出字段才是真正的绑定目标；非匿名的未导出字段跳过。
		if !f.IsExported() && !f.Anonymous {
			continue
		}
		if f.Type.Kind() == reflect.Struct && f.Type != emptyT && f.Type != timeT {
			if err := walkFields(f.Type, pattern, pathParams, steps, vals, base+f.Offset); err != nil {
				return err
			}
			continue
		}
		jsonField := strings.Split(f.Tag.Get("json"), ",")[0]
		if jsonField == "" {
			jsonField = f.Name
		}
		fb := fieldBinder{jsonField: jsonField, offset: base + f.Offset, typ: f.Type}
		src, name, defaultVal, hasDefault, err := parseBindSource(f.Tag.Get("bind"))
		if err != nil {
			return fmt.Errorf("field %s.%s: %w", t, f.Name, err)
		}
		fb.source, fb.name, fb.defaultVal, fb.hasDefault = src, name, defaultVal, hasDefault
		if src == srcHeader {
			// 启动期固化规范头名，serve 期直接查 map，绕开
			// Header.Values 每请求的 canonicalMIMEHeaderKey 分配。
			fb.canon = textproto.CanonicalMIMEHeaderKey(name)
		}
		if src == srcPath && !pathParams[name] {
			return fmt.Errorf("field %s.%s: path parameter %q not present in pattern %q", t, f.Name, name, pattern)
		}
		if src != srcJSON {
			// JSON 体字段由 encoding/json 整体解码，bind 计划不需要逐字段
			// 写入闭包；仅 path/query/header/default 需要字符串→标量 assigner。
			// 因此 JSON 体内允许任意可 JSON 反序列化的类型（[]int64、嵌套对象等）。
			assign, multi, err := makeAssigner(f.Type)
			if err != nil {
				return fmt.Errorf("field %s.%s: %w", t, f.Name, err)
			}
			fb.assign, fb.multi = assign, multi
		}
		rules := parseValidateRules(f.Tag.Get("validate"))
		fb.required = rules.required
		if rules.required && src != srcJSON {
			// path/query/header/default：bind 阶段同时裁决「缺失」与「解析后为零值」。
			fb.requiredCheck = makeRequiredCheck(f.Type)
		}
		*steps = append(*steps, fb)
		// 校验违规标签与 bind 违规一致：绑定源用参数名（query/header/path），JSON 用字段名。
		label := jsonField
		if name != "" {
			label = name
		}
		checks, err := makeValidators(label, f.Type, base+f.Offset, rules, rules.required && src == srcJSON)
		if err != nil {
			return fmt.Errorf("field %s.%s: %w", t, f.Name, err)
		}
		*vals = append(*vals, checks...)
	}
	return nil
}

// parseBindSource 解析 bind tag："path:id"、"query:page"、"header:X-Request-Id"、"default=5"。
// path/query/header 可携带逗号分隔选项，目前支持 default=<v>：
// 例如 "query:status,default=all"。空或 "json" 表示 JSON 绑定。
func parseBindSource(tag string) (src bindSource, name, defaultVal string, hasDefault bool, err error) {
	simple := func(prefix string, src bindSource, canon bool) (bindSource, string, string, bool, error) {
		rest := strings.TrimPrefix(tag, prefix)
		name, opts, _ := strings.Cut(rest, ",")
		if name == "" {
			return srcJSON, "", "", false, fmt.Errorf("bind tag %q: empty %s name", tag, strings.TrimSuffix(prefix, ":"))
		}
		defaultVal, hasDefault := "", false
		for opts != "" {
			var opt string
			opt, opts, _ = strings.Cut(opts, ",")
			switch {
			case opt == "":
				// 容忍尾逗号/空选项。
			case strings.HasPrefix(opt, "default="):
				defaultVal = strings.TrimPrefix(opt, "default=")
				if defaultVal == "" {
					return srcJSON, "", "", false, fmt.Errorf("bind tag %q: empty default value", tag)
				}
				hasDefault = true
			default:
				return srcJSON, "", "", false, fmt.Errorf(
					"bind tag %q: unknown option %q (want default=<v>)", tag, opt)
			}
		}
		if canon {
			name = http.CanonicalHeaderKey(name)
		}
		return src, name, defaultVal, hasDefault, nil
	}
	switch {
	case tag == "", tag == "json":
		return srcJSON, "", "", false, nil
	case strings.HasPrefix(tag, "default="):
		v := strings.TrimPrefix(tag, "default=")
		if v == "" {
			return srcJSON, "", "", false, fmt.Errorf("bind tag %q: empty default value", tag)
		}
		return srcDefault, "", v, true, nil
	case strings.HasPrefix(tag, "path:"):
		return simple("path:", srcPath, false)
	case strings.HasPrefix(tag, "query:"):
		return simple("query:", srcQuery, false)
	case strings.HasPrefix(tag, "header:"):
		return simple("header:", srcHeader, true)
	default:
		return srcJSON, "", "", false, fmt.Errorf(
			"unknown bind source %q (want path:<name>, query:<name>, header:<name>, default=<v> or json)", tag)
	}
}

// makeAssigner 为字段类型生成零反射写入闭包。
// 支持：string、bool、全部整数/浮点、[]string、time.Time(RFC3339)、time.Duration。
func makeAssigner(ft reflect.Type) (assign func(unsafe.Pointer, string) error, multi func(unsafe.Pointer, []string) error, err error) {
	switch ft.Kind() {
	case reflect.String:
		return func(p unsafe.Pointer, raw string) error {
			*(*string)(p) = raw
			return nil
		}, nil, nil
	case reflect.Bool:
		return func(p unsafe.Pointer, raw string) error {
			v, perr := strconv.ParseBool(raw)
			if perr != nil {
				return fmt.Errorf("value %q is not a valid boolean", raw)
			}
			*(*bool)(p) = v
			return nil
		}, nil, nil
	case reflect.Int:
		return parseIntAssigner[int](ft), nil, nil
	case reflect.Int8:
		return parseIntAssigner[int8](ft), nil, nil
	case reflect.Int16:
		return parseIntAssigner[int16](ft), nil, nil
	case reflect.Int32:
		return parseIntAssigner[int32](ft), nil, nil
	case reflect.Int64:
		if ft == reflect.TypeOf(time.Duration(0)) {
			return func(p unsafe.Pointer, raw string) error {
				v, perr := time.ParseDuration(raw)
				if perr != nil {
					return fmt.Errorf("value %q is not a valid duration", raw)
				}
				*(*time.Duration)(p) = v
				return nil
			}, nil, nil
		}
		return parseIntAssigner[int64](ft), nil, nil
	case reflect.Uint:
		return parseUintAssigner[uint](ft), nil, nil
	case reflect.Uint8:
		return parseUintAssigner[uint8](ft), nil, nil
	case reflect.Uint16:
		return parseUintAssigner[uint16](ft), nil, nil
	case reflect.Uint32:
		return parseUintAssigner[uint32](ft), nil, nil
	case reflect.Uint64:
		return parseUintAssigner[uint64](ft), nil, nil
	case reflect.Float32:
		return parseFloatAssigner[float32](ft), nil, nil
	case reflect.Float64:
		return parseFloatAssigner[float64](ft), nil, nil
	case reflect.Slice:
		if ft.Elem().Kind() != reflect.String {
			return nil, nil, fmt.Errorf("slice fields only support []string in bind plans (got %s)", ft)
		}
		return nil, func(p unsafe.Pointer, raw []string) error {
			*(*[]string)(p) = raw
			return nil
		}, nil
	case reflect.Struct:
		if ft == reflect.TypeOf(time.Time{}) {
			return func(p unsafe.Pointer, raw string) error {
				v, perr := time.Parse(time.RFC3339, raw)
				if perr != nil {
					return fmt.Errorf("value %q is not a valid RFC3339 timestamp", raw)
				}
				*(*time.Time)(p) = v
				return nil
			}, nil, nil
		}
		return nil, nil, fmt.Errorf("unsupported bind type %s (only scalars, []string, time.Time)", ft)
	default:
		return nil, nil, fmt.Errorf("unsupported bind type %s", ft)
	}
}

// 按宽度写入助手：编译期消除大小分支（docs/design/04 §3 热路径纪律）。
func parseIntAssigner[T int | int8 | int16 | int32 | int64](ft reflect.Type) func(unsafe.Pointer, string) error {
	bits := ft.Bits()
	return func(p unsafe.Pointer, raw string) error {
		v, perr := strconv.ParseInt(raw, 10, bits)
		if perr != nil {
			return fmt.Errorf("value %q is not a valid %s", raw, ft)
		}
		*(*T)(p) = T(v)
		return nil
	}
}

func parseUintAssigner[T uint | uint8 | uint16 | uint32 | uint64](ft reflect.Type) func(unsafe.Pointer, string) error {
	bits := ft.Bits()
	return func(p unsafe.Pointer, raw string) error {
		v, perr := strconv.ParseUint(raw, 10, bits)
		if perr != nil {
			return fmt.Errorf("value %q is not a valid %s", raw, ft)
		}
		*(*T)(p) = T(v)
		return nil
	}
}

func parseFloatAssigner[T float32 | float64](ft reflect.Type) func(unsafe.Pointer, string) error {
	bits := ft.Bits()
	return func(p unsafe.Pointer, raw string) error {
		v, perr := strconv.ParseFloat(raw, bits)
		if perr != nil {
			return fmt.Errorf("value %q is not a valid %s", raw, ft)
		}
		*(*T)(p) = T(v)
		return nil
	}
}

// decodeJSON 从请求体解码 JSON 到 req，DisallowUnknownFields 默认开启。
// 空体合法（交给 required 校验裁决）；MaxBytesError 原样上抛触发 413。
// 注：Go 1.27 encoding/json（v2 内核）的 v1 Decoder 不再提供 Reset，无法池化复用。
func decodeJSON(r *http.Request, req any) error {
	if r.Body == nil {
		return nil
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(req); err != nil {
		if err == io.EOF {
			return nil
		}
		return Invalidf("request body is not valid JSON").WithCause(err)
	}
	if dec.More() {
		return Invalidf("request body contains unexpected trailing content")
	}
	return nil
}

// rawQueryValue 按 ParseQuery 语义在 RawQuery 中找首个匹配值（单值绑定额消费 raws[0]，
// 即首次出现）。与 r.URL.Query() 的一致性：& 分隔、首个 = 分键值、QueryUnescape 失败
// 或含分号的对被跳过（ParseQuery 对其报错且丢弃该对，Query() 丢弃错误保留成功对）。
func rawQueryValue(raw, name string) (string, bool) {
	for raw != "" {
		var pair string
		pair, raw, _ = strings.Cut(raw, "&")
		if pair == "" || strings.Contains(pair, ";") {
			continue
		}
		key, val, _ := strings.Cut(pair, "=")
		uk, kerr := url.QueryUnescape(key)
		if kerr != nil || uk != name {
			continue
		}
		uv, verr := url.QueryUnescape(val)
		if verr != nil {
			continue
		}
		return uv, true
	}
	return "", false
}

// bind 执行计划绑定：path → query → header → default；JSON 字段在 decodeJSON 步骤处理。
func (p *bindPlan) bind(r *http.Request, ptr unsafe.Pointer) []FieldViolation {
	if p.reqEmpty {
		return nil
	}
	var out []FieldViolation
	var q url.Values
	if p.hasQuery && p.hasMultiQuery {
		q = r.URL.Query() // 仅 []string 字段需要整表；纯单值查询走 rawQueryValue 零分配扫描
	}
	for _, s := range p.steps {
		// 违规字段名优先用绑定参数名（path:id → "id"），与 API 文档中的参数一致。
		field := s.jsonField
		if s.name != "" {
			field = s.name
		}
		var raws []string
		var present bool
		switch s.source {
		case srcPath:
			// 栈上单值切片，避免每次请求的 []string 堆分配。
			var one [1]string
			if v := r.PathValue(s.name); v != "" {
				one[0] = v
				raws, present = one[:], true
			}
		case srcQuery:
			if p.hasMultiQuery {
				if vs, ok := q[s.name]; ok && len(vs) > 0 {
					raws, present = vs, true
				}
			} else if v, ok := rawQueryValue(r.URL.RawQuery, s.name); ok {
				// 栈上单值切片，与 srcPath 同法，避免 map+[]string 两次堆分配。
				var one [1]string
				one[0] = v
				raws, present = one[:], true
			}
		case srcHeader:
			if vs := r.Header[s.canon]; len(vs) > 0 {
				raws, present = vs, true
			}
		case srcDefault:
			var one [1]string
			if s.hasDefault {
				one[0] = s.defaultVal
				raws, present = one[:], true
			}
		case srcJSON:
			continue
		}
		if !present {
			switch {
			case s.hasDefault:
				// 参数缺省时回填 default（query:status,default=all 等）。
				fieldPtr := unsafe.Add(ptr, s.offset)
				if s.multi != nil {
					if derr := s.multi(fieldPtr, []string{s.defaultVal}); derr != nil {
						out = append(out, FieldViolation{Field: field, Rule: "parse", Message: derr.Error()})
					}
				} else if derr := s.assign(fieldPtr, s.defaultVal); derr != nil {
					out = append(out, FieldViolation{Field: field, Rule: "parse", Message: derr.Error()})
				}
			case s.required:
				out = append(out, FieldViolation{Field: field, Rule: "required",
					Message: fmt.Sprintf("parameter %q is required", s.name)})
			}
			continue
		}
		fieldPtr := unsafe.Add(ptr, s.offset)
		var berr error
		if s.multi != nil {
			// []string 字段只有 multi 闭包；单值与重复值都走它。
			berr = s.multi(fieldPtr, raws)
		} else {
			berr = s.assign(fieldPtr, raws[0])
		}
		if berr != nil {
			out = append(out, FieldViolation{Field: field, Rule: "parse", Message: berr.Error()})
			continue
		}
		if s.required && s.requiredCheck != nil && !s.requiredCheck(fieldPtr) {
			out = append(out, FieldViolation{Field: field, Rule: "required",
				Message: fmt.Sprintf("parameter %q must not be empty", s.name)})
		}
	}
	return out
}

// validate 执行启动期固化的校验闭包与自定义接口；全量收集非首错即停。
func (p *bindPlan) validate(ptr unsafe.Pointer, req any) []FieldViolation {
	if p.reqEmpty {
		return nil
	}
	var out []FieldViolation
	for _, v := range p.vals {
		if ok, rule, detail := v.check(unsafe.Add(ptr, v.offset)); !ok {
			out = append(out, FieldViolation{Field: v.field, Rule: rule, Message: detail})
		}
	}
	if p.hasCustomVal {
		if v, ok := req.(interface{ Validate() error }); ok {
			if err := v.Validate(); err != nil {
				if ge, isGE := AsError(err); isGE && ge.Kind == KindInvalidArgument && len(ge.Fields) > 0 {
					out = append(out, ge.Fields...)
				} else {
					out = append(out, FieldViolation{Field: "", Rule: "validate", Message: err.Error()})
				}
			}
		}
	}
	if p.hasCustomValCtx {
		// ValidateWithContext 需要请求级 ctx；由泛型闭包在 dispatch 中调用（见 app.go）。
	}
	return out
}

// validateWithContext 执行 ValidateWithContext(ctx) 自定义校验。
func (p *bindPlan) validateWithContext(ctx context.Context, req any) []FieldViolation {
	if !p.hasCustomValCtx {
		return nil
	}
	v, ok := req.(interface {
		ValidateWithContext(context.Context) error
	})
	if !ok {
		return nil
	}
	if err := v.ValidateWithContext(ctx); err != nil {
		if ge, isGE := AsError(err); isGE && ge.Kind == KindInvalidArgument && len(ge.Fields) > 0 {
			return ge.Fields
		}
		return []FieldViolation{{Field: "", Rule: "validate", Message: err.Error()}}
	}
	return nil
}

// reqHasJSONField 判断结构体是否存在 JSON 绑定字段（决定是否读请求体）。
func reqHasJSONField(t reflect.Type) bool {
	emptyT := reflect.TypeOf(Empty{})
	timeT := reflect.TypeOf(time.Time{})
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		// 匿名嵌入字段（类型名可为小写，f.IsExported()==false）必须继续下探——
		// 其导出字段才是真正的绑定目标；非匿名的未导出字段跳过。
		if !f.IsExported() && !f.Anonymous {
			continue
		}
		if f.Type.Kind() == reflect.Struct && f.Type != emptyT && f.Type != timeT {
			if reqHasJSONField(f.Type) {
				return true
			}
			continue
		}
		bindTag := f.Tag.Get("bind")
		if bindTag == "" || bindTag == "json" {
			j := strings.Split(f.Tag.Get("json"), ",")[0]
			if j != "" && j != "-" {
				return true
			}
		}
	}
	return false
}
