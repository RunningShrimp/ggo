// Package config provides typed JSON, env, and secretfile loading with Dynamic[T] hot reload.
package config

import (
	"bytes"
	"context"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/RunningShrimp/ggo/core/spi"
)

type Option func(*loader) error

type loader struct {
	file, env, prefix, secretRoot string
	allowMissing                  bool
	src                           spi.ConfigSource
	validator                     func(any) error
}

func opt(ok bool, msg string, fn func(*loader)) Option {
	return func(l *loader) error {
		if !ok {
			return errors.New(msg)
		}
		fn(l)
		return nil
	}
}

func WithFile(p string) Option {
	return opt(p != "", "config: empty file", func(l *loader) { l.file = p })
}
func WithEnv(e string) Option {
	return opt(e != "" && safeEnv(e), "config: bad env", func(l *loader) { l.env = e })
}
func WithEnvPrefix(p string) Option {
	return opt(p != "", "config: empty prefix", func(l *loader) { l.prefix = p })
}
func WithSecretRoot(d string) Option {
	return opt(d != "", "config: empty secret root", func(l *loader) { l.secretRoot = d })
}
func WithAllowMissingFile() Option { return opt(true, "", func(l *loader) { l.allowMissing = true }) }
func WithSource(s spi.ConfigSource) Option {
	return opt(s != nil, "config: nil source", func(l *loader) { l.src = s })
}
func WithValidator(fn func(any) error) Option {
	return opt(fn != nil, "config: nil validator", func(l *loader) { l.validator = fn })
}

func newLoader(opts []Option) (*loader, error) {
	l := &loader{}
	for _, o := range opts {
		if o == nil {
			return nil, errors.New("config: nil option")
		}
		if err := o(l); err != nil {
			return nil, err
		}
	}
	return l, nil
}

func Load[T any](opts ...Option) (*T, error) {
	l, err := newLoader(opts)
	if err != nil {
		return nil, err
	}
	var data []byte
	if l.src != nil {
		ev, err := l.src.Load(context.Background())
		if err != nil {
			return nil, fmt.Errorf("config: source %s: %w", l.src.Name(), err)
		}
		if ev.Format != spi.FormatUnknown && ev.Format != spi.FormatJSON {
			return nil, fmt.Errorf("config: unsupported format %d", ev.Format)
		}
		data = ev.Data
	}
	return build[T](l, data)
}

func build[T any](l *loader, override []byte) (*T, error) {
	cfg := new(T)
	rv := reflect.ValueOf(cfg).Elem()
	err := walk(rv, "", func(f reflect.StructField, fv reflect.Value, _ string) error {
		if def := f.Tag.Get("default"); def != "" {
			return setScalar(fv, def, f.Name)
		}
		return nil
	})
	for _, path := range jsonFiles(l) {
		if err != nil {
			break
		}
		b, rerr := os.ReadFile(path) //nolint:gosec // caller-supplied path
		if rerr != nil {
			if (!l.allowMissing && path == l.file) || !errors.Is(rerr, os.ErrNotExist) {
				err = fmt.Errorf("config: read %s: %w", path, rerr)
			}
		} else {
			err = applyJSON(rv, b)
		}
	}
	if err == nil && len(override) > 0 {
		err = applyJSON(rv, override)
	}
	if err == nil {
		p := ""
		if l.prefix != "" {
			p = strings.ToUpper(strings.TrimSuffix(l.prefix, "_")) + "_"
		}
		err = walk(rv, "", func(f reflect.StructField, fv reflect.Value, path string) error {
			if p != "" {
				if val, ok := os.LookupEnv(p + strings.ToUpper(path)); ok {
					if e := setScalar(fv, val, f.Name); e != nil {
						return e
					}
				}
			}
			if raw := f.Tag.Get("secretfile"); raw != "" {
				if fv.Kind() != reflect.String {
					return fmt.Errorf("config: secretfile %s requires string", f.Name)
				}
				b, rerr := readSecret(l.secretRoot, os.ExpandEnv(raw))
				if rerr != nil {
					return fmt.Errorf("config: secretfile %s: %w", f.Name, rerr)
				}
				fv.SetString(strings.TrimRight(string(b), "\n\r"))
			}
			return nil
		})
	}
	if err != nil {
		return nil, err
	}
	if v, ok := any(cfg).(interface{ Validate() error }); ok {
		if err := v.Validate(); err != nil {
			return nil, fmt.Errorf("config: validate: %w", err)
		}
	}
	if l.validator != nil {
		if err := l.validator(cfg); err != nil {
			return nil, fmt.Errorf("config: validate: %w", err)
		}
	}
	return cfg, nil
}

func jsonFiles(l *loader) []string {
	if l.file == "" {
		return nil
	}
	if l.env == "" {
		return []string{l.file}
	}
	ext := filepath.Ext(l.file)
	return []string{l.file, strings.TrimSuffix(l.file, ext) + "." + l.env + ext}
}

type Dynamic[T any] struct {
	cur     atomic.Pointer[T]
	mu      sync.Mutex
	version string
}

func (d *Dynamic[T]) Get() *T { return d.cur.Load() }

func Watch[T any](ctx context.Context, src spi.ConfigSource, onErr func(error), opts ...Option) (*Dynamic[T], error) {
	if ctx == nil || src == nil {
		return nil, errors.New("config: Watch requires ctx and src")
	}
	l, err := newLoader(opts)
	if err != nil {
		return nil, err
	}
	ev, err := src.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("config: load %s: %w", src.Name(), err)
	}
	if ev.Format != spi.FormatUnknown && ev.Format != spi.FormatJSON {
		return nil, fmt.Errorf("config: unsupported format %d", ev.Format)
	}
	initCfg, err := build[T](l, ev.Data)
	if err != nil {
		return nil, err
	}
	d := &Dynamic[T]{version: ev.Version}
	d.cur.Store(initCfg)
	ch, err := src.Watch(ctx)
	if err != nil {
		return nil, err
	}
	if ch == nil {
		return d, nil
	}
	go d.loop(ctx, ch, l, onErr)
	return d, nil
}

func (d *Dynamic[T]) loop(ctx context.Context, ch <-chan spi.ConfigEvent, l *loader, onErr func(error)) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			d.handle(ev, l, onErr)
		}
	}
}

func (d *Dynamic[T]) handle(ev spi.ConfigEvent, l *loader, onErr func(error)) {
	var uerr error
	func() {
		defer func() {
			if r := recover(); r != nil {
				uerr = fmt.Errorf("config: reload panic: %v", r)
				slog.Error("config: reload panic", "panic", r)
			}
		}()
		d.mu.Lock()
		defer d.mu.Unlock()
		if !versionNewer(ev.Version, d.version) {
			uerr = fmt.Errorf("config: out-of-order version %q", ev.Version)
		} else if ev.Format != spi.FormatUnknown && ev.Format != spi.FormatJSON {
			uerr = fmt.Errorf("config: unsupported format %d", ev.Format)
		} else if next, err := build[T](l, ev.Data); err != nil {
			uerr = err
		} else {
			d.version = ev.Version
			d.cur.Store(next)
		}
	}()
	if uerr != nil && onErr != nil {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("config: onErr panic", "panic", r)
			}
		}()
		onErr(uerr)
	}
}

func versionNewer(next, cur string) bool {
	if cur == "" {
		return true
	}
	if next == "" {
		return false
	}
	if a, b := parseVer(next), parseVer(cur); a != nil && b != nil {
		return slices.Compare(a, b) > 0
	}
	return next > cur
}

func parseVer(s string) []uint64 {
	parts := strings.Split(strings.TrimPrefix(s, "v"), ".")
	out := make([]uint64, len(parts))
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return nil
		}
		out[i] = n
	}
	for len(out) > 1 && out[len(out)-1] == 0 {
		out = out[:len(out)-1]
	}
	return out
}

type visitKey struct {
	ptr  uintptr
	kind reflect.Kind
}

func Redact[T any](v *T) map[string]any {
	if v == nil {
		return nil
	}
	rv := reflect.ValueOf(v).Elem()
	if rv.Kind() != reflect.Struct {
		return nil
	}
	out, _ := redact(rv, map[visitKey]bool{}).(map[string]any)
	if out == nil {
		return map[string]any{}
	}
	return out
}

func hasTextMarshaler(v reflect.Value) bool {
	tm := reflect.TypeFor[encoding.TextMarshaler]()
	return v.Type().Implements(tm) || (v.CanAddr() && v.Addr().Type().Implements(tm))
}

func redact(v reflect.Value, seen map[visitKey]bool) any {
	if !v.IsValid() {
		return nil
	}
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return nil
		}
		if v.Kind() == reflect.Pointer {
			vk := visitKey{v.Pointer(), reflect.Pointer}
			if seen[vk] {
				return "<cycle>"
			}
			seen[vk] = true
			defer delete(seen, vk)
		}
		return redact(v.Elem(), seen)
	case reflect.Struct:
		if hasTextMarshaler(v) {
			return v.Interface()
		}
		out, exported := map[string]any{}, 0
		for i := range v.Type().NumField() {
			f, fv := v.Type().Field(i), v.Field(i)
			if !f.IsExported() {
				continue
			}
			exported++
			if f.Anonymous {
				if sub, ok := redact(fv, seen).(map[string]any); ok {
					for k, val := range sub {
						out[k] = val
					}
					continue
				}
			}
			if f.Tag.Get("secret") == "true" || f.Tag.Get("mask") == "true" || f.Tag.Get("secretfile") != "" {
				out[jsonName(f)] = "***REDACTED***"
			} else {
				out[jsonName(f)] = redact(fv, seen)
			}
		}
		if exported == 0 {
			return v.Interface()
		}
		return out
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && !v.IsNil() && v.Len() > 0 {
			vk := visitKey{v.Pointer(), reflect.Slice}
			if seen[vk] {
				return "<cycle>"
			}
			seen[vk] = true
			defer delete(seen, vk)
		}
		out := make([]any, v.Len())
		for i := range v.Len() {
			out[i] = redact(v.Index(i), seen)
		}
		return out
	case reflect.Map:
		if v.IsNil() {
			return nil
		}
		vk := visitKey{v.Pointer(), reflect.Map}
		if seen[vk] {
			return "<cycle>"
		}
		seen[vk] = true
		defer delete(seen, vk)
		out := make(map[string]any, v.Len())
		for it := v.MapRange(); it.Next(); {
			out[fmt.Sprint(it.Key().Interface())] = redact(it.Value(), seen)
		}
		return out
	default:
		return v.Interface()
	}
}

func applyJSON(v reflect.Value, data []byte) error {
	var tree map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&tree); err != nil {
		return fmt.Errorf("config: parse json: %w", err)
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		if err == nil {
			return errors.New("config: trailing json data")
		}
		return fmt.Errorf("config: trailing json data: %w", err)
	}
	fixDurations(v, tree)
	b, err := json.Marshal(tree)
	if err != nil {
		return err
	}
	d2 := json.NewDecoder(bytes.NewReader(b))
	d2.DisallowUnknownFields()
	return d2.Decode(v.Addr().Interface())
}

func fixDurations(v reflect.Value, node map[string]any) {
	for i := range v.Type().NumField() {
		f, fv := v.Type().Field(i), v.Field(i)
		if !f.IsExported() {
			continue
		}
		if f.Anonymous && fv.Kind() == reflect.Struct {
			fixDurations(fv, node)
			continue
		}
		raw, ok := node[jsonName(f)]
		if !ok {
			continue
		}
		if fv.Type() == reflect.TypeFor[time.Duration]() {
			if s, ok := raw.(string); ok {
				if d, err := time.ParseDuration(s); err == nil {
					node[jsonName(f)] = int64(d)
				}
			}
		} else if sub, ok := raw.(map[string]any); ok && fv.Kind() == reflect.Struct && !isText(fv) {
			fixDurations(fv, sub)
		}
	}
}

func readSecret(rootDir, path string) ([]byte, error) {
	if rootDir == "" {
		return nil, errors.New("WithSecretRoot is required for secretfile")
	}
	if path == "" {
		return nil, errors.New("empty path")
	}
	root, err := os.OpenRoot(rootDir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, 64*1024+1))
	if err == nil && len(b) > 64*1024 {
		return nil, errors.New("secret exceeds 64KiB")
	}
	return b, err
}

func walk(v reflect.Value, path string, fn func(reflect.StructField, reflect.Value, string) error) error {
	for i := range v.Type().NumField() {
		f, fv := v.Type().Field(i), v.Field(i)
		if !f.IsExported() {
			continue
		}
		if f.Anonymous && fv.Kind() == reflect.Struct {
			if err := walk(fv, path, fn); err != nil {
				return err
			}
			continue
		}
		seg := camelToSnake(jsonName(f))
		if path != "" {
			seg = path + "_" + seg
		}
		if fv.Kind() == reflect.Struct && fv.Type().NumField() > 0 && !isText(fv) {
			if err := walk(fv, seg, fn); err != nil {
				return err
			}
			continue
		}
		if err := fn(f, fv, seg); err != nil {
			return err
		}
	}
	return nil
}

func isText(fv reflect.Value) bool {
	return fv.CanAddr() && fv.Addr().Type().Implements(reflect.TypeFor[encoding.TextUnmarshaler]())
}

func setScalar(fv reflect.Value, s, name string) error {
	if fv.Type() == reflect.TypeFor[time.Duration]() {
		d, err := time.ParseDuration(s)
		if err != nil {
			return fmt.Errorf("config: %s: %w", name, err)
		}
		fv.SetInt(int64(d))
		return nil
	}
	if isText(fv) {
		return fv.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(s))
	}
	var err error
	switch fv.Kind() {
	case reflect.String:
		fv.SetString(s)
	case reflect.Bool:
		var b bool
		if b, err = strconv.ParseBool(s); err == nil {
			fv.SetBool(b)
		}
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		var n int64
		if n, err = strconv.ParseInt(s, 10, fv.Type().Bits()); err == nil {
			fv.SetInt(n)
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		var n uint64
		if n, err = strconv.ParseUint(s, 10, fv.Type().Bits()); err == nil {
			fv.SetUint(n)
		}
	case reflect.Float32, reflect.Float64:
		var f float64
		if f, err = strconv.ParseFloat(s, fv.Type().Bits()); err == nil {
			fv.SetFloat(f)
		}
	default:
		return fmt.Errorf("config: %s: unsupported kind %s", name, fv.Kind())
	}
	if err != nil {
		return fmt.Errorf("config: %s: %w", name, err)
	}
	return nil
}

func jsonName(f reflect.StructField) string {
	for _, k := range []string{"json", "yaml"} {
		if n, _, _ := strings.Cut(f.Tag.Get(k), ","); n != "" && n != "-" {
			return n
		}
	}
	return f.Name
}

func camelToSnake(s string) string {
	r := []rune(s)
	var b strings.Builder
	for i, c := range r {
		if unicode.IsUpper(c) {
			if i > 0 && (unicode.IsLower(r[i-1]) || unicode.IsDigit(r[i-1]) || (i+1 < len(r) && unicode.IsLower(r[i+1]))) {
				b.WriteByte('_')
			}
			c = unicode.ToLower(c)
		}
		b.WriteRune(c)
	}
	return b.String()
}

func safeEnv(env string) bool {
	return strings.IndexFunc(env, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_')
	}) == -1
}
