package core

import (
	"fmt"
	"net/url"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
	"unsafe"
)

// validateRules 是 validate tag 的解析产物。
type validateRules struct {
	required         bool
	min              *float64 // 数字下限；字符串/切片为长度下限
	max              *float64
	gt, gte, lt, lte *float64
	oneOf            []string
	format           string // uuid | email | url | datetime
	dive             bool
}

// parseValidateRules 解析 "required,min=1,max=10,oneof=a|b,uuid,dive,omitempty"。
// 未知或畸形规则在启动期报错（fail-fast，docs/design/01 §3.3）。
func parseValidateRules(tag string) (validateRules, error) {
	var r validateRules
	if tag == "" {
		return r, nil
	}
	for _, part := range strings.Split(tag, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		key, val, hasVal := strings.Cut(part, "=")
		switch key {
		case "omitempty":
			if hasVal {
				return r, fmt.Errorf("validate rule %q must not have a value", key)
			}
		case "required":
			if hasVal {
				return r, fmt.Errorf("validate rule %q must not have a value", key)
			}
			r.required = true
		case "min", "max", "gt", "gte", "lt", "lte":
			f, err := parseFloatRule(val, hasVal)
			if err != nil {
				return r, fmt.Errorf("invalid %s rule %q: %w", key, part, err)
			}
			switch key {
			case "min":
				r.min = &f
			case "max":
				r.max = &f
			case "gt":
				r.gt = &f
			case "gte":
				r.gte = &f
			case "lt":
				r.lt = &f
			case "lte":
				r.lte = &f
			}
		case "oneof":
			if !hasVal || val == "" {
				return r, fmt.Errorf("validate rule %q requires at least one value", key)
			}
			r.oneOf = strings.Split(val, "|")
		case "uuid", "email", "url", "datetime":
			if hasVal {
				return r, fmt.Errorf("validate rule %q must not have a value", key)
			}
			r.format = key
		case "dive":
			if hasVal {
				return r, fmt.Errorf("validate rule %q must not have a value", key)
			}
			r.dive = true
		default:
			return r, fmt.Errorf("unknown validate rule %q", key)
		}
	}
	return r, nil
}

func parseFloatRule(v string, hasVal bool) (float64, error) {
	if !hasVal {
		return 0, fmt.Errorf("numeric rule missing value")
	}
	return strconv.ParseFloat(v, 64)
}

// makeValidators 为字段的每条规则生成运行期校验闭包。
// 校验只作用于非零值：空值交给 required 裁决（docs/design/01 §3.4）。
// addRequired 为 JSON（或 default）绑定字段编译零值 required 检查；
// path/query/header 的 required 在 bind 阶段裁决（含缺失与零值）。
func makeValidators(field string, ft reflect.Type, offset uintptr, rules validateRules, addRequired bool) ([]valueValidator, error) {
	var out []valueValidator
	add := func(check func(unsafe.Pointer) (bool, string, string)) {
		out = append(out, valueValidator{field: field, offset: offset, check: check})
	}
	if addRequired {
		zc := makeRequiredCheck(ft)
		add(func(p unsafe.Pointer) (bool, string, string) {
			if zc(p) {
				return true, "", ""
			}
			return false, "required", "must not be empty"
		})
	}
	kind := ft.Kind()
	isString := kind == reflect.String
	isNum := kind == reflect.Int || kind == reflect.Int8 || kind == reflect.Int16 || kind == reflect.Int32 || kind == reflect.Int64 ||
		kind == reflect.Uint || kind == reflect.Uint8 || kind == reflect.Uint16 || kind == reflect.Uint32 || kind == reflect.Uint64 ||
		kind == reflect.Float32 || kind == reflect.Float64
	isSliceStr := kind == reflect.Slice && ft.Elem().Kind() == reflect.String
	isBool := kind == reflect.Bool

	if isNum && ft != reflect.TypeOf(time.Duration(0)) {
		if rules.min != nil {
			lb := *rules.min
			add(func(p unsafe.Pointer) (bool, string, string) {
				v := numValue(p, kind)
				if !numNonZero(v) {
					return true, "", ""
				}
				if v < lb {
					return false, "min", fmt.Sprintf("must be at least %s", formatNum(lb))
				}
				return true, "", ""
			})
		}
		if rules.max != nil {
			ub := *rules.max
			add(func(p unsafe.Pointer) (bool, string, string) {
				v := numValue(p, kind)
				if !numNonZero(v) {
					return true, "", ""
				}
				if v > ub {
					return false, "max", fmt.Sprintf("must be at most %s", formatNum(ub))
				}
				return true, "", ""
			})
		}
		for _, pair := range []struct {
			bound *float64
			rule  string
			cmp   func(v, b float64) bool
			msg   string
		}{
			{rules.gt, "gt", func(v, b float64) bool { return v > b }, "must be greater than"},
			{rules.gte, "gte", func(v, b float64) bool { return v >= b }, "must be greater than or equal"},
			{rules.lt, "lt", func(v, b float64) bool { return v < b }, "must be less than"},
			{rules.lte, "lte", func(v, b float64) bool { return v <= b }, "must be less than or equal"},
		} {
			if pair.bound == nil {
				continue
			}
			b, ruleName := *pair.bound, pair.rule
			cmp, msg := pair.cmp, pair.msg
			add(func(p unsafe.Pointer) (bool, string, string) {
				v := numValue(p, kind)
				if !numNonZero(v) {
					return true, "", ""
				}
				if !cmp(v, b) {
					return false, ruleName, fmt.Sprintf("%s %s", msg, formatNum(b))
				}
				return true, "", ""
			})
		}
	}
	if isString || isSliceStr {
		if rules.min != nil {
			lb := int(*rules.min)
			add(func(p unsafe.Pointer) (bool, string, string) {
				n := strLen(p, isSliceStr)
				if n == 0 {
					return true, "", ""
				}
				if n < lb {
					return false, "min", fmt.Sprintf("must contain at least %d %s", lb, lenUnit(isSliceStr))
				}
				return true, "", ""
			})
		}
		if rules.max != nil {
			ub := int(*rules.max)
			add(func(p unsafe.Pointer) (bool, string, string) {
				n := strLen(p, isSliceStr)
				if n == 0 {
					return true, "", ""
				}
				if n > ub {
					return false, "max", fmt.Sprintf("must contain at most %d %s", ub, lenUnit(isSliceStr))
				}
				return true, "", ""
			})
		}
	}
	if len(rules.oneOf) > 0 && isString {
		allowed := rules.oneOf
		add(func(p unsafe.Pointer) (bool, string, string) {
			v := *(*string)(p)
			if v == "" {
				return true, "", ""
			}
			for _, a := range allowed {
				if v == a {
					return true, "", ""
				}
			}
			return false, "oneof", fmt.Sprintf("must be one of: %s", strings.Join(allowed, ", "))
		})
	}
	if rules.format != "" {
		if !isString {
			return nil, fmt.Errorf("format rule %q requires a string field (got %s)", rules.format, ft)
		}
		validator := formatValidator(rules.format)
		if validator == nil {
			return nil, fmt.Errorf("unknown format rule %q (want uuid, email, url or datetime)", rules.format)
		}
		add(func(p unsafe.Pointer) (bool, string, string) {
			v := *(*string)(p)
			if v == "" {
				return true, "", ""
			}
			if !validator(v) {
				return false, rules.format, fmt.Sprintf("must be a valid %s", rules.format)
			}
			return true, "", ""
		})
	}
	_ = isBool // bool 字段只有 required 语义（bind 阶段），无区间校验
	return out, nil
}

// makeRequiredCheck 编译字段类型对应的非零判断闭包（true = 满足 required）。
// 与 go-playground/validator 的 required 语义对齐：零值即为缺失。
func makeRequiredCheck(ft reflect.Type) func(unsafe.Pointer) bool {
	timeT := reflect.TypeOf(time.Time{})
	kind := ft.Kind() // 启动期捕获，避免热路径闭包每次调用 ft.Kind()
	switch {
	case ft == timeT:
		return func(p unsafe.Pointer) bool { return !(*(*time.Time)(p)).IsZero() }
	}
	switch kind {
	case reflect.String:
		return func(p unsafe.Pointer) bool { return len(*(*string)(p)) > 0 }
	case reflect.Bool:
		return func(p unsafe.Pointer) bool { return *(*bool)(p) }
	case reflect.Slice:
		return func(p unsafe.Pointer) bool { return (*sliceHeader)(p).Len > 0 }
	case reflect.Map:
		// Map 的运行时布局无稳定公开承诺，保留反射读取（唯一残余，见验证缺口登记表）。
		return func(p unsafe.Pointer) bool {
			v := reflect.NewAt(ft, p).Elem() // ggo:allow GGO009 — U-P507-2 登记的 Map required 唯一残余
			return v.Len() > 0               // ggo:allow GGO009 — U-P507-2 登记的 Map required 唯一残余
		}
	case reflect.Pointer, reflect.Chan, reflect.Func, reflect.UnsafePointer:
		// 指针/channel/func/unsafe.Pointer 字段均为单个指针字：非 nil 即非零。
		return func(p unsafe.Pointer) bool { return *(*unsafe.Pointer)(p) != nil }
	case reflect.Interface:
		// interface 的第一个字是类型字：类型字非 nil 即接口本身非 nil
		// （持有 typed-nil 指针的接口不是 nil interface，与 reflect.IsNil 语义一致）。
		return func(p unsafe.Pointer) bool { return *(*unsafe.Pointer)(p) != nil }
	case reflect.Array:
		size := ft.Size()
		if size == 0 {
			return func(p unsafe.Pointer) bool { return false }
		}
		return func(p unsafe.Pointer) bool {
			for _, b := range unsafe.Slice((*byte)(p), size) {
				if b != 0 {
					return true
				}
			}
			return false
		}
	case reflect.Complex64:
		return func(p unsafe.Pointer) bool { return *(*complex64)(p) != 0 }
	case reflect.Complex128:
		return func(p unsafe.Pointer) bool { return *(*complex128)(p) != 0 }
	case reflect.Uintptr:
		return func(p unsafe.Pointer) bool { return *(*uintptr)(p) != 0 }
	case reflect.Struct:
		return func(p unsafe.Pointer) bool { return true } // 嵌套 struct 无 required 语义
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return func(p unsafe.Pointer) bool { return numValue(p, kind) != 0 }
	default:
		return func(p unsafe.Pointer) bool { return false }
	}
}

// formatValidator 返回内置格式校验函数；全部手写正则，零第三方依赖。
func formatValidator(name string) func(string) bool {
	switch name {
	case "uuid":
		return regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`).MatchString
	case "email":
		return regexp.MustCompile(`^[^\s@]+@[^\s@]+\.[^\s@]{2,}$`).MatchString
	case "url":
		return func(s string) bool {
			u, err := url.ParseRequestURI(s)
			if err != nil {
				return false
			}
			return (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
		}
	case "datetime":
		return func(s string) bool {
			_, err := time.Parse(time.RFC3339, s)
			return err == nil
		}
	default:
		return nil
	}
}

// sliceHeader 与运行时 slice 的 (ptr, len, cap) 三字布局对齐（reflect.SliceHeader 同布局），
// 仅用于 required 的 len 判断，避免热路径上的 reflect.NewAt 分配。
type sliceHeader struct {
	Data unsafe.Pointer
	Len  int
	Cap  int
}

// numValue 按类型从偏移读取 float64 数值。
func numValue(p unsafe.Pointer, kind reflect.Kind) float64 {
	switch kind {
	case reflect.Int:
		return float64(*(*int)(p))
	case reflect.Int8:
		return float64(*(*int8)(p))
	case reflect.Int16:
		return float64(*(*int16)(p))
	case reflect.Int32:
		return float64(*(*int32)(p))
	case reflect.Int64:
		return float64(*(*int64)(p))
	case reflect.Uint:
		return float64(*(*uint)(p))
	case reflect.Uint8:
		return float64(*(*uint8)(p))
	case reflect.Uint16:
		return float64(*(*uint16)(p))
	case reflect.Uint32:
		return float64(*(*uint32)(p))
	case reflect.Uint64:
		return float64(*(*uint64)(p))
	case reflect.Float32:
		return float64(*(*float32)(p))
	case reflect.Float64:
		return *(*float64)(p)
	default:
		return 0
	}
}

func numNonZero(v float64) bool { return v != 0 }

func strLen(p unsafe.Pointer, isSlice bool) int {
	if isSlice {
		return len(*(*[]string)(p))
	}
	return utf8.RuneCountInString(*(*string)(p))
}

func lenUnit(isSlice bool) string {
	if isSlice {
		return "items"
	}
	return "characters"
}

func formatNum(v float64) string {
	if v == float64(int64(v)) {
		return fmt.Sprintf("%d", int64(v))
	}
	return fmt.Sprintf("%g", v)
}
