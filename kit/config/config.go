// Package config provides typed JSON, env, and secretfile loading with Dynamic[T] hot reload.
package config

import (
	"bytes"
	"context"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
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

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
)

type Option func(*loader) error

type loader struct {
	file, env, prefix, root, secretRoot string
	allowMissing                        bool
	src                                 spi.ConfigSource
	srcs                                []spi.ConfigSource
	validator                           func(any) error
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
func WithRoot(dir string) Option {
	return opt(dir != "", "config: empty root", func(l *loader) { l.root = dir })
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
	return opt(!contract.IsNil(s), "config: nil source", func(l *loader) { l.src = s })
}
func WithSources(srcs ...spi.ConfigSource) Option {
	srcs = slices.Clone(srcs)
	valid := len(srcs) > 0 && !slices.ContainsFunc(srcs, func(s spi.ConfigSource) bool { return contract.IsNil(s) })
	return opt(valid, "config: empty or nil sources", func(l *loader) { l.srcs = append(l.srcs, srcs...) })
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
	return LoadLayered[T](opts...)
}

// LoadLayered overlays JSON sources after files and before env and secretfile.
func LoadLayered[T any](opts ...Option) (*T, error) {
	l, err := newLoader(opts)
	if err != nil {
		return nil, err
	}
	if l.src != nil {
		l.srcs = append([]spi.ConfigSource{l.src}, l.srcs...)
	}
	layers := make([]spi.ConfigEvent, len(l.srcs))
	for i, src := range l.srcs {
		if layers[i], err = src.Load(context.Background()); err != nil {
			return nil, fmt.Errorf("config: source %s: %w", src.Name(), err)
		}
	}
	return build[T](l, layers...)
}

func build[T any](l *loader, overrides ...spi.ConfigEvent) (*T, error) {
	read := os.ReadFile
	if l.root != "" {
		root, err := os.OpenRoot(l.root)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		read = root.ReadFile
	}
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
		b, rerr := read(path)
		if rerr != nil {
			if (!l.allowMissing && path == l.file) || !errors.Is(rerr, os.ErrNotExist) {
				err = fmt.Errorf("config: read %s: %w", path, rerr)
			}
		} else {
			err = applyJSON(rv, b)
		}
	}
	for _, ev := range overrides {
		if ev.Format != spi.FormatUnknown && ev.Format != spi.FormatJSON {
			return nil, fmt.Errorf("config: unsupported format %d", ev.Format)
		}
		if err == nil && len(ev.Data) > 0 {
			err = applyJSON(rv, ev.Data)
		}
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
	cur       atomic.Pointer[T]
	mu        sync.Mutex
	version   string
	registry  sync.Mutex
	callbacks []*OnChangeFunc[T]
}

func (d *Dynamic[T]) Get() *T { return d.cur.Load() }

type OnChangeFunc[T any] func(prev, next *T) error

// OnChange registers a reversible operation on read-only snapshots. The
// returned function unsubscribes it starting with the next update.
func (d *Dynamic[T]) OnChange(fn OnChangeFunc[T]) func() {
	d.registry.Lock()
	d.callbacks = append(d.callbacks, &fn)
	d.registry.Unlock()
	return func() {
		d.registry.Lock()
		defer d.registry.Unlock()
		d.callbacks = slices.DeleteFunc(d.callbacks, func(cb *OnChangeFunc[T]) bool { return cb == &fn })
	}
}

func (fn OnChangeFunc[T]) call(prev, next *T) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("config: OnChange panic: %v", p)
		}
	}()
	return fn(prev, next)
}

func (d *Dynamic[T]) apply(next *T) error {
	d.registry.Lock()
	fns := slices.Clone(d.callbacks)
	d.registry.Unlock()
	prev := d.Get()
	for i, fn := range fns {
		if err := fn.call(prev, next); err != nil {
			for _, undo := range slices.Backward(fns[:i]) {
				err = errors.Join(err, undo.call(next, prev))
			}
			return err
		}
	}
	return nil
}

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
	initCfg, err := build[T](l, ev)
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
			}
		}()
		d.mu.Lock()
		defer d.mu.Unlock()
		if !versionNewer(ev.Version, d.version) {
			uerr = fmt.Errorf("config: out-of-order version %q", ev.Version)
		} else if next, err := build[T](l, ev); err != nil {
			uerr = err
		} else if uerr = d.apply(next); uerr == nil {
			d.version = ev.Version
			d.cur.Store(next)
		}
	}()
	if uerr != nil {
		if onErr == nil {
			slog.Error("config: reload failed", "error", uerr)
			return
		}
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
	// SHA-256 content IDs from mounted and Koanf sources have no ordering.
	if len(next) == 64 && len(cur) == 64 {
		_, a := hex.DecodeString(next)
		_, b := hex.DecodeString(cur)
		if a == nil && b == nil {
			return next != cur
		}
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
	kind := v.Kind()
	if kind == reflect.Invalid || (kind == reflect.Pointer || kind == reflect.Interface || kind == reflect.Map) && v.IsNil() {
		return nil
	}
	if kind == reflect.Pointer || kind == reflect.Map || kind == reflect.Slice && v.Len() > 0 {
		key := visitKey{v.Pointer(), kind}
		if seen[key] {
			return "<cycle>"
		}
		seen[key] = true
		defer delete(seen, key)
	}
	switch kind {
	case reflect.Pointer, reflect.Interface:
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
					maps.Copy(out, sub)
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
		out := make([]any, v.Len())
		for i := range v.Len() {
			out[i] = redact(v.Index(i), seen)
		}
		return out
	case reflect.Map:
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
		seg := camelToSnake(jsonName(f))
		if f.Anonymous && fv.Kind() == reflect.Struct {
			seg = path
		} else if path != "" {
			seg = path + "_" + seg
		}
		if fv.Kind() == reflect.Struct && (f.Anonymous || fv.NumField() > 0 && !isText(fv)) {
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
	if isText(fv) {
		return fv.Addr().Interface().(encoding.TextUnmarshaler).UnmarshalText([]byte(s))
	}
	var value any
	var err error
	switch fv.Kind() {
	case reflect.String:
		value = s
	case reflect.Bool:
		value, err = strconv.ParseBool(s)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		if fv.Type() == reflect.TypeFor[time.Duration]() {
			value, err = time.ParseDuration(s)
		} else {
			value, err = strconv.ParseInt(s, 10, fv.Type().Bits())
		}
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		value, err = strconv.ParseUint(s, 10, fv.Type().Bits())
	case reflect.Float32, reflect.Float64:
		value, err = strconv.ParseFloat(s, fv.Type().Bits())
	default:
		return fmt.Errorf("config: %s: unsupported kind %s", name, fv.Kind())
	}
	if err != nil {
		return fmt.Errorf("config: %s: %w", name, err)
	}
	fv.Set(reflect.ValueOf(value).Convert(fv.Type()))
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
