// Package config 提供强类型分层配置加载与脱敏引擎（docs/design/02 §1）。
// 层级从低到高：struct default 标签 → 基础文件 → 环境差异文件 → 环境变量
// 覆盖 → secretfile 挂载；校验复用 core validate 标签语法子集，启动期
// 一次性报告全部错误。禁止包级全局单例。
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
)

// Option 是 Load 的构造选项。
type Option func(*loader) error

type loader struct {
	file         string
	env          string
	envPrefix    string
	allowMissing bool
}

// WithFile 指定基础配置文件（.json / .yaml / .yml）。
func WithFile(path string) Option {
	return func(l *loader) error {
		if path == "" {
			return fmt.Errorf("config: empty file path")
		}
		l.file = path
		return nil
	}
}

// WithEnv 指定环境差异文件 config.<env>.<ext>（与基础文件同目录）。
func WithEnv(env string) Option {
	return func(l *loader) error {
		if env == "" {
			return fmt.Errorf("config: empty env name")
		}
		l.env = env
		return nil
	}
}

// WithEnvPrefix 指定环境变量前缀（嵌套路径映射：APP_DB_MAX_OPEN_CONNS）。
func WithEnvPrefix(prefix string) Option {
	return func(l *loader) error {
		if prefix == "" {
			return fmt.Errorf("config: empty env prefix")
		}
		l.envPrefix = prefix
		return nil
	}
}

// WithAllowMissingFile 允许文件不存在（CI/本地开发便利）。
func WithAllowMissingFile() Option {
	return func(l *loader) error {
		l.allowMissing = true
		return nil
	}
}

// Load 加载、合并、校验并返回强类型配置；任一必填缺失或范围越界直接报错。
func Load[T any](opts ...Option) (*T, error) {
	l := &loader{}
	for _, o := range opts {
		if err := o(l); err != nil {
			return nil, err
		}
	}
	cfg := new(T)
	applyDefaults(cfg)

	if l.file != "" {
		data, err := os.ReadFile(l.file) //nolint:gosec // 路径由调用方显式给定
		if err != nil {
			if l.allowMissing && errors.Is(err, os.ErrNotExist) {
				data = nil
			} else {
				return nil, fmt.Errorf("config: read %s: %w", l.file, err)
			}
		}
		if data != nil {
			tree, err := parseTree(l.file, data)
			if err != nil {
				return nil, err
			}
			if err := mergeTree(cfg, tree); err != nil {
				return nil, err
			}
		}
	}
	if l.env != "" && l.file != "" {
		envPath := envDiffPath(l.file, l.env)
		data, err := os.ReadFile(envPath) //nolint:gosec // 同上
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("config: read %s: %w", envPath, err)
		}
		if err == nil {
			tree, err := parseTree(envPath, data)
			if err != nil {
				return nil, err
			}
			if err := mergeTree(cfg, tree); err != nil {
				return nil, err
			}
		}
	}
	if err := applyEnv(cfg, l.envPrefix); err != nil {
		return nil, err
	}
	if err := applySecretFiles(cfg); err != nil {
		return nil, err
	}
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}
	return cfg, nil
}

// envDiffPath 推导环境差异文件路径并防御目录穿越（env 名只允许字母数字-_）。
func envDiffPath(base, env string) string {
	for _, c := range env {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return ""
		}
	}
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	return stem + "." + env + ext
}

// Redact 返回安全可日志打印的配置快照；secret:"true"/mask:"true" 字段替换。
func Redact[T any](cfg *T) map[string]any {
	out := make(map[string]any)
	redactValue(reflect.ValueOf(cfg).Elem(), out)
	return out
}

const redacted = "***REDACTED***"

func redactValue(v reflect.Value, out map[string]any) {
	switch v.Kind() {
	case reflect.Struct:
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			key := jsonName(f)
			if isSecret(f) {
				out[key] = redacted
				continue
			}
			fv := v.Field(i)
			if fv.Kind() == reflect.Struct {
				nested := make(map[string]any)
				redactValue(fv, nested)
				out[key] = nested
				continue
			}
			out[key] = fv.Interface()
		}
	}
}

func isSecret(f reflect.StructField) bool {
	return f.Tag.Get("secret") == "true" || f.Tag.Get("mask") == "true" ||
		f.Tag.Get("secretfile") != ""
}

// jsonName 取字段键名：json tag → yaml tag → 字段名小写。
// 同一个键用于配置文件合并、Redact 与 applyEnv 的环境变量名，三者必须同口径。
// 只写 yaml tag 的结构体若回退到字段名小写，多单词字段会丢下划线
// （HMACSecret → HMACSECRET），与部署文档里的 ORDERKIT_JWT_HMAC_SECRET 对不上。
func jsonName(f reflect.StructField) string {
	if name := tagName(f.Tag.Get("json")); name != "" {
		return name
	}
	if name := tagName(f.Tag.Get("yaml")); name != "" {
		return name
	}
	return strings.ToLower(f.Name)
}

func tagName(tag string) string {
	if tag == "" || tag == "-" {
		return ""
	}
	if idx := strings.Index(tag, ","); idx >= 0 {
		tag = tag[:idx]
	}
	return tag
}

// applyDefaults 填充 default:"..." 编译期安全默认值。
func applyDefaults(cfg any) {
	v := reflect.ValueOf(cfg)
	if v.Kind() != reflect.Pointer {
		return
	}
	walkStruct(v.Elem(), func(f reflect.StructField, fv reflect.Value) {
		def, ok := f.Tag.Lookup("default")
		if !ok || def == "" {
			return
		}
		setScalar(fv, def)
	})
}

// walkStruct 深度遍历导出字段；fn 在每个可设置叶子上调用。
func walkStruct(v reflect.Value, fn func(reflect.StructField, reflect.Value)) {
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		fv := v.Field(i)
		if fv.Kind() == reflect.Struct && f.Anonymous {
			walkStruct(fv, fn)
			continue
		}
		if fv.Kind() == reflect.Struct && fv.Type().NumField() > 0 {
			walkStruct(fv, fn)
			continue
		}
		fn(f, fv)
	}
}

// mergeTree 把解析树合入结构体（只覆盖文件中出现的键）。
func mergeTree(cfg any, tree map[string]any) error {
	var merge func(v reflect.Value, node map[string]any, path string) error
	merge = func(v reflect.Value, node map[string]any, path string) error {
		if v.Kind() != reflect.Struct {
			return fmt.Errorf("config: cannot merge into non-struct at %q", path)
		}
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			key := jsonName(f)
			raw, ok := node[key]
			if !ok {
				continue
			}
			fv := v.Field(i)
			fpath := path + "." + key
			switch fv.Kind() {
			case reflect.Struct:
				sub, ok := raw.(map[string]any)
				if !ok {
					return fmt.Errorf("config: %s: expected object", fpath)
				}
				if err := merge(fv, sub, fpath); err != nil {
					return err
				}
			case reflect.Slice:
				rawList, ok := raw.([]any)
				if !ok {
					pl, ok2 := raw.(*[]any)
					if !ok2 {
						return fmt.Errorf("config: %s: expected list", fpath)
					}
					rawList = *pl
				}
				items := rawList
				out := reflect.MakeSlice(fv.Type(), len(items), len(items))
				for j, item := range items {
					if err := setFromAny(out.Index(j), item, fmt.Sprintf("%s[%d]", fpath, j)); err != nil {
						return err
					}
				}
				fv.Set(out)
			default:
				if err := setFromAny(fv, raw, fpath); err != nil {
					return err
				}
			}
		}
		return nil
	}
	return merge(reflect.ValueOf(cfg).Elem(), tree, "$")
}

// setFromAny 把解析值写入字段（类型收窄 + 明确报错）。
func setFromAny(fv reflect.Value, raw any, path string) error {
	switch fv.Kind() {
	case reflect.String:
		s, ok := raw.(string)
		if !ok {
			return fmt.Errorf("config: %s: want string, got %T", path, raw)
		}
		fv.SetString(s)
	case reflect.Bool:
		b, ok := raw.(bool)
		if !ok {
			return fmt.Errorf("config: %s: want bool, got %T", path, raw)
		}
		fv.SetBool(b)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		n, ok := toInt(raw)
		if !ok {
			return fmt.Errorf("config: %s: want int, got %T", path, raw)
		}
		fv.SetInt(n)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n, ok := toInt(raw)
		if !ok || n < 0 {
			return fmt.Errorf("config: %s: want uint, got %T", path, raw)
		}
		fv.SetUint(uint64(n))
	case reflect.Float32, reflect.Float64:
		f, ok := toFloat(raw)
		if !ok {
			return fmt.Errorf("config: %s: want float, got %T", path, raw)
		}
		fv.SetFloat(f)
	default:
		return fmt.Errorf("config: %s: unsupported field kind %s", path, fv.Kind())
	}
	return nil
}

func toInt(raw any) (int64, bool) {
	switch v := raw.(type) {
	case int:
		return int64(v), true
	case int64:
		return v, true
	case float64:
		if v == float64(int64(v)) {
			return int64(v), true
		}
	case string:
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			return n, true
		}
	}
	return 0, false
}

func toFloat(raw any) (float64, bool) {
	switch v := raw.(type) {
	case float64:
		return v, true
	case int:
		return float64(v), true
	case int64:
		return float64(v), true
	case string:
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return f, true
		}
	}
	return 0, false
}

// setScalar 按字符串设置标量字段（default/env 共用）。
func setScalar(fv reflect.Value, s string) {
	switch fv.Kind() {
	case reflect.String:
		fv.SetString(s)
	case reflect.Bool:
		if b, err := strconv.ParseBool(s); err == nil {
			fv.SetBool(b)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			fv.SetInt(n)
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		if n, err := strconv.ParseUint(s, 10, 64); err == nil {
			fv.SetUint(n)
		}
	case reflect.Float32, reflect.Float64:
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			fv.SetFloat(f)
		}
	}
}

// applyEnv 按前缀 + 嵌套下划线映射覆盖（只覆盖显式设置的变量）。
// 嵌套段与 camelCase 字段名均转 SNAKE_CASE：APP_DB_MAX_OPEN_CONN。
func applyEnv(cfg any, prefix string) error {
	if prefix == "" {
		return nil
	}
	prefix = strings.ToUpper(prefix)
	if !strings.HasSuffix(prefix, "_") {
		prefix += "_"
	}
	var walk func(v reflect.Value, path string) error
	walk = func(v reflect.Value, path string) error {
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			fv := v.Field(i)
			seg := camelToSnake(jsonName(f))
			fpath := seg
			if path != "" {
				fpath = path + "_" + seg
			}
			if fv.Kind() == reflect.Struct && fv.Type().NumField() > 0 {
				if err := walk(fv, fpath); err != nil {
					return err
				}
				continue
			}
			name := prefix + strings.ToUpper(fpath)
			if val, ok := os.LookupEnv(name); ok {
				setScalar(fv, val)
			}
		}
		return nil
	}
	return walk(reflect.ValueOf(cfg).Elem(), "")
}

// camelToSnake 把 maxOpenConn 转成 max_open_conn。
func camelToSnake(s string) string {
	var b strings.Builder
	for i, c := range s {
		if c >= 'A' && c <= 'Z' {
			if i > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(c - 'A' + 'a')
			continue
		}
		b.WriteRune(c)
	}
	return b.String()
}

// applySecretFiles 读取 secretfile 标签指定的挂载文件内容到 string 字段。
func applySecretFiles(cfg any) error {
	var walk func(v reflect.Value) error
	walk = func(v reflect.Value) error {
		t := v.Type()
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				continue
			}
			fv := v.Field(i)
			if fv.Kind() == reflect.Struct && fv.Type().NumField() > 0 {
				if err := walk(fv); err != nil {
					return err
				}
				continue
			}
			if raw := f.Tag.Get("secretfile"); raw != "" {
				if fv.Kind() != reflect.String {
					return fmt.Errorf("config: secretfile on non-string field %s", f.Name)
				}
				path := os.ExpandEnv(raw)
				if path == "" {
					return fmt.Errorf("config: secretfile path for %s resolved to empty", f.Name)
				}
				data, err := os.ReadFile(path) //nolint:gosec // 挂载路径由部署方声明
				if err != nil {
					return fmt.Errorf("config: read secret %s: %w", path, err)
				}
				fv.SetString(strings.TrimRight(string(data), "\n\r"))
			}
		}
		return nil
	}
	return walk(reflect.ValueOf(cfg).Elem())
}
