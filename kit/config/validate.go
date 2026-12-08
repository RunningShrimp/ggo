package config

import (
	"fmt"
	"reflect"
	"strconv"
	"strings"
)

// configError 汇总启动期全部配置错误（一次性报告，拒绝运行期踩雷）。
type configError struct {
	violations []string
}

func (e *configError) Error() string {
	return "config: " + strings.Join(e.violations, "; ")
}

// validateConfig 按 validate 标签子集（required / gte=N / lte=N）校验，
// 全量收集违规后一次性返回（docs/design/02 §1.2）。
func validateConfig(cfg any) error {
	ce := &configError{}
	var walk func(v reflect.Value, path string)
	walk = func(v reflect.Value, path string) {
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			fv := v.Field(i)
			fpath := path + "." + jsonName(f)
			if fv.Kind() == reflect.Struct && fv.Type().NumField() > 0 {
				walk(fv, fpath)
				continue
			}
			rules := f.Tag.Get("validate")
			if rules == "" || rules == "-" {
				continue
			}
			for _, rule := range strings.Split(rules, ",") {
				rule = strings.TrimSpace(rule)
				switch {
				case rule == "required":
					if fv.IsZero() {
						ce.violations = append(ce.violations, fpath+": required")
					}
				case strings.HasPrefix(rule, "gte="):
					if n, ok := numeric(fv); ok {
						bound, _ := strconv.ParseFloat(rule[4:], 64)
						if float64(n) < bound {
							ce.violations = append(ce.violations, fmt.Sprintf("%s: gte=%s violated (got %d)", fpath, rule[4:], n))
						}
					}
				case strings.HasPrefix(rule, "lte="):
					if n, ok := numeric(fv); ok {
						bound, _ := strconv.ParseFloat(rule[4:], 64)
						if float64(n) > bound {
							ce.violations = append(ce.violations, fmt.Sprintf("%s: lte=%s violated (got %d)", fpath, rule[4:], n))
						}
					}
				}
			}
		}
	}
	walk(reflect.ValueOf(cfg).Elem(), "")
	if len(ce.violations) > 0 {
		return ce
	}
	return nil
}

func numeric(v reflect.Value) (int64, bool) {
	switch v.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return v.Int(), true
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return int64(v.Uint()), true
	case reflect.Float32, reflect.Float64:
		return int64(v.Float()), true
	}
	return 0, false
}
