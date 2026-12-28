// Package config provides typed JSON, env, and secretfile loading with Dynamic[T] hot reload.
package config

import (
	"bytes"
	"cmp"
	"context"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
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

// Option configures Load, LoadLayered, and Watch.
type Option func(*loader) error

type loader struct {
	file, env, prefix, root, secretRoot string
	allowMissing                        bool
	src                                 spi.ConfigSource
	srcs                                []spi.ConfigSource
	layers                              []spi.ConfigEvent
	validator                           func(any) error
}

// WithFile sets the base JSON config file path.
func WithFile(p string) Option {
	return contract.CheckedOption(p != "", "config: empty file", func(l *loader) { l.file = p })
}

// WithRoot confines config file reads to dir via os.OpenRoot.
func WithRoot(dir string) Option {
	return contract.CheckedOption(dir != "", "config: empty root", func(l *loader) { l.root = dir })
}

// WithEnv selects the environment overlay file (e.g. app.<env>.json).
func WithEnv(e string) Option {
	return contract.CheckedOption(safeEnv.MatchString(e), "config: bad env", func(l *loader) { l.env = e })
}

// WithEnvPrefix enables environment variable overrides using the given prefix.
func WithEnvPrefix(p string) Option {
	return contract.CheckedOption(p != "", "config: empty prefix", func(l *loader) { l.prefix = p })
}

// WithSecretRoot confines secretfile tag reads to dir via os.OpenInRoot.
func WithSecretRoot(d string) Option {
	return contract.CheckedOption(d != "", "config: empty secret root", func(l *loader) { l.secretRoot = d })
}

// WithAllowMissingFile ignores os.ErrNotExist when reading the base file.
func WithAllowMissingFile() Option {
	return contract.CheckedOption(true, "", func(l *loader) { l.allowMissing = true })
}

// WithSource adds a single JSON spi.ConfigSource overlaid after files.
func WithSource(s spi.ConfigSource) Option {
	return contract.CheckedOption(!contract.IsNil(s), "config: nil source", func(l *loader) { l.src = s })
}

// WithSources appends JSON spi.ConfigSource layers overlaid after WithSource.
func WithSources(srcs ...spi.ConfigSource) Option {
	srcs = slices.Clone(srcs)
	valid := len(srcs) > 0 && !slices.ContainsFunc(srcs, func(s spi.ConfigSource) bool { return contract.IsNil(s) })
	return contract.CheckedOption(valid, "config: empty or nil sources", func(l *loader) {
		l.srcs = append(l.srcs, srcs...)
	})
}

// WithValidator registers a post-load validation hook executed after Validate().
func WithValidator(fn func(any) error) Option {
	return contract.CheckedOption(fn != nil, "config: nil validator", func(l *loader) { l.validator = fn })
}

// Load populates a struct of type T using the configured defaults, files,
// sources, environment variables, and secret files.
func Load[T any](opts ...Option) (*T, error) { return LoadLayered[T](opts...) }

func (l *loader) loadLayers(ctx context.Context) error {
	srcs := l.srcs
	if l.src != nil {
		srcs = append([]spi.ConfigSource{l.src}, srcs...)
	}
	l.layers = make([]spi.ConfigEvent, len(srcs))
	for i, src := range srcs {
		ev, err := src.Load(ctx)
		if err != nil {
			return fmt.Errorf("config: source %s: %w", src.Name(), err)
		}
		l.layers[i] = ev
	}
	return nil
}

// LoadLayered overlays JSON sources after files and before env and secretfile.
func LoadLayered[T any](opts ...Option) (*T, error) {
	l := &loader{}
	if err := contract.ApplyOptions(l, opts, "config: nil option"); err != nil {
		return nil, err
	}
	if err := l.loadLayers(context.Background()); err != nil {
		return nil, err
	}
	return build[T](l)
}

func build[T any](l *loader, overrides ...spi.ConfigEvent) (*T, error) {
	cfg := new(T)
	rv := reflect.ValueOf(cfg).Elem()
	if rv.Kind() != reflect.Struct {
		return nil, fmt.Errorf("config: target type %s must be a struct", rv.Type())
	}
	read := os.ReadFile
	if l.root != "" {
		root, err := os.OpenRoot(l.root)
		if err != nil {
			return nil, err
		}
		defer root.Close()
		read = root.ReadFile
	}
	var hits int
	err := walk(rv, "", &hits, map[reflect.Type]bool{}, func(f reflect.StructField, fv reflect.Value, _ string) error {
		if def := f.Tag.Get("default"); def != "" {
			hits++
			return setScalar(fv, def, f.Name)
		}
		return nil
	})
	for _, path := range jsonFiles(l) {
		if err != nil {
			break
		}
		if b, rerr := read(path); rerr == nil {
			err = applyJSON(rv, b)
		} else if (!l.allowMissing && path == l.file) || !errors.Is(rerr, os.ErrNotExist) {
			err = fmt.Errorf("config: read %s: %w", path, rerr)
		}
	}
	for _, ev := range append(l.layers[:len(l.layers):len(l.layers)], overrides...) {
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
		err = walk(rv, "", &hits, map[reflect.Type]bool{}, func(f reflect.StructField, fv reflect.Value, path string) error {
			if val, ok := os.LookupEnv(p + strings.ToUpper(path)); p != "" && ok {
				hits++
				if e := setScalar(fv, val, f.Name); e != nil {
					return e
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
				hits++
				fv.SetString(strings.TrimRight(string(b), "\n\r"))
			}
			return nil
		})
	}
	if err != nil {
		return nil, err
	}
	if v, ok := any(cfg).(interface{ Validate() error }); ok {
		err = v.Validate()
	}
	if err == nil && l.validator != nil {
		err = l.validator(cfg)
	}
	if err != nil {
		return nil, fmt.Errorf("config: validate: %w", err)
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

// Dynamic holds the latest validated configuration snapshot for lock-free reads.
type Dynamic[T any] struct {
	cur       atomic.Pointer[T]
	version   string // owned by the single watch loop
	registry  sync.Mutex
	callbacks []*OnChangeFunc[T]
}

// Get returns the current configuration snapshot.
func (d *Dynamic[T]) Get() *T { return d.cur.Load() }

// OnChangeFunc applies or reverts a transition from prev to next.
type OnChangeFunc[T any] func(prev, next *T) error

// OnChange registers a reversible operation on read-only snapshots. The
// returned function unsubscribes it starting with the next update.
func (d *Dynamic[T]) OnChange(fn OnChangeFunc[T]) func() {
	if fn == nil {
		return func() {}
	}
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

// Watch loads the initial configuration from src and applies strictly newer
// valid updates received from src.Watch until ctx is canceled.
func Watch[T any](ctx context.Context, src spi.ConfigSource, onErr func(error), opts ...Option) (*Dynamic[T], error) {
	if ctx == nil || contract.IsNil(src) {
		return nil, errors.New("config: Watch requires ctx and src")
	}
	l := &loader{}
	if err := contract.ApplyOptions(l, opts, "config: nil option"); err != nil {
		return nil, err
	}
	if err := l.loadLayers(ctx); err != nil {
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
	if ch != nil {
		go d.loop(ctx, ch, l, onErr)
	}
	return d, nil
}

func (d *Dynamic[T]) loop(ctx context.Context, ch <-chan spi.ConfigEvent, l *loader, onErr func(error)) {
	defer func() {
		if r := recover(); r != nil {
			slog.Error("config: watch loop panic", "panic", r)
		}
	}()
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

var contentID = regexp.MustCompile("^[[:xdigit:]]{64}$")

type parsedVer struct {
	core []uint64
	pre  []string
}

func versionNewer(next, cur string) bool {
	if cur == "" || next == "" {
		return cur == ""
	}
	if a, oka := parseVer(next); oka {
		if b, okb := parseVer(cur); okb {
			return compareVer(a, b) > 0
		}
	}
	// SHA-256 content IDs from mounted and Koanf sources have no ordering.
	if contentID.MatchString(next) && contentID.MatchString(cur) {
		return next != cur
	}
	return next > cur
}

func parseVer(s string) (parsedVer, bool) {
	s = strings.TrimPrefix(s, "v")
	s, _, _ = strings.Cut(s, "+") // build metadata does not affect precedence
	coreStr, preStr, hasPre := strings.Cut(s, "-")
	if coreStr == "" {
		return parsedVer{}, false
	}
	parts := strings.Split(coreStr, ".")
	core := make([]uint64, len(parts))
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 64)
		if err != nil {
			return parsedVer{}, false
		}
		core[i] = n
	}
	for len(core) > 1 && core[len(core)-1] == 0 {
		core = core[:len(core)-1]
	}
	var pre []string
	if hasPre {
		if preStr == "" {
			return parsedVer{}, false
		}
		pre = strings.Split(preStr, ".")
		if slices.Contains(pre, "") {
			return parsedVer{}, false
		}
	}
	return parsedVer{core: core, pre: pre}, true
}

func compareVer(a, b parsedVer) int {
	if c := slices.Compare(a.core, b.core); c != 0 {
		return c
	}
	if len(a.pre) == 0 && len(b.pre) == 0 {
		return 0
	}
	if len(a.pre) == 0 {
		return 1 // release > pre-release
	}
	if len(b.pre) == 0 {
		return -1
	}
	for i := range min(len(a.pre), len(b.pre)) {
		pa, pb := a.pre[i], b.pre[i]
		if pa == pb {
			continue
		}
		na, erra := strconv.ParseUint(pa, 10, 64)
		nb, errb := strconv.ParseUint(pb, 10, 64)
		switch {
		case erra == nil && errb == nil:
			return cmp.Compare(na, nb)
		case erra == nil:
			return -1 // numeric < non-numeric per SemVer 2.0
		case errb == nil:
			return 1
		default:
			return cmp.Compare(pa, pb)
		}
	}
	return cmp.Compare(len(a.pre), len(b.pre))
}

type visitKey struct {
	ptr  uintptr
	typ  reflect.Type
	size int
	cap  int
}

// Redact converts struct v into a map with secret, mask, and secretfile fields
// replaced by "***REDACTED***", omitting json:"-" fields and breaking cycles.
func Redact[T any](v *T) map[string]any {
	if v == nil {
		return nil
	}
	rv := reflect.ValueOf(v).Elem()
	if rv.Kind() != reflect.Struct {
		return nil
	}
	if out, ok := redact(rv, map[visitKey]bool{}).(map[string]any); ok {
		return out
	}
	return map[string]any{}
}

func hasTextMarshaler(v reflect.Value) bool {
	tm := reflect.TypeFor[encoding.TextMarshaler]()
	return v.Type().Implements(tm) || (v.CanAddr() && v.Addr().Type().Implements(tm))
}

func isSecretTag(f reflect.StructField) bool {
	return f.Tag.Get("secret") == "true" || f.Tag.Get("mask") == "true" || f.Tag.Get("secretfile") != ""
}

func isJSONIgnored(f reflect.StructField) bool {
	return f.Tag.Get("json") == "-"
}

func redact(v reflect.Value, seen map[visitKey]bool) any {
	kind := v.Kind()
	if kind == reflect.Invalid ||
		(kind == reflect.Pointer || kind == reflect.Interface || kind == reflect.Map) && v.IsNil() {
		return nil
	}
	if kind == reflect.Pointer || kind == reflect.Map || (kind == reflect.Slice && v.Len() > 0) {
		key := visitKey{ptr: v.Pointer(), typ: v.Type()}
		if kind == reflect.Slice {
			key.size = v.Len()
			key.cap = v.Cap()
		}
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
		type fieldVal struct {
			name string
			val  any
		}
		out, exported := map[string]any{}, 0
		var outer []fieldVal
		for f, fv := range v.Fields() {
			if !f.IsExported() {
				continue
			}
			exported++
			if isJSONIgnored(f) {
				continue
			}
			if isSecretTag(f) {
				outer = append(outer, fieldVal{name: jsonName(f), val: "***REDACTED***"})
				continue
			}
			if f.Anonymous {
				if sub, ok := redact(fv, seen).(map[string]any); ok {
					maps.Copy(out, sub)
					continue
				}
				if fv.Kind() == reflect.Pointer && fv.IsNil() && fv.Type().Elem().Kind() == reflect.Struct {
					continue
				}
			}
			outer = append(outer, fieldVal{name: jsonName(f), val: redact(fv, seen)})
		}
		// Apply direct outer fields after embedded structs so outer fields shadow embedded ones.
		for _, item := range outer {
			out[item.name] = item.val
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

func structTarget(fv reflect.Value) (reflect.Value, bool) {
	if fv.Kind() == reflect.Pointer && fv.Type().Elem().Kind() == reflect.Struct {
		if fv.IsNil() {
			return reflect.New(fv.Type().Elem()).Elem(), true
		}
		return fv.Elem(), false
	}
	return fv, false
}

func lookupCaseInsensitive(node map[string]any, name string) (string, any, bool) {
	if raw, ok := node[name]; ok {
		return name, raw, true
	}
	for k, raw := range node {
		if strings.EqualFold(k, name) {
			return k, raw, true
		}
	}
	return "", nil, false
}

func fixDurations(v reflect.Value, node map[string]any) {
	for f, fv := range v.Fields() {
		if !f.IsExported() {
			continue
		}
		target, _ := structTarget(fv)
		if f.Anonymous && target.Kind() == reflect.Struct && !isText(target) {
			fixDurations(target, node)
			continue
		}
		key, raw, ok := lookupCaseInsensitive(node, jsonName(f))
		if !ok {
			continue
		}
		ft := fv.Type()
		if ft == reflect.TypeFor[time.Duration]() || ft == reflect.TypeFor[*time.Duration]() {
			if s, ok := raw.(string); ok {
				if d, err := time.ParseDuration(s); err == nil {
					node[key] = int64(d)
				}
			}
			continue
		}
		if sub, ok := raw.(map[string]any); ok && target.Kind() == reflect.Struct && !isText(target) {
			fixDurations(target, sub)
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
	f, err := os.OpenInRoot(rootDir, path)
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

func walk(
	v reflect.Value, path string, hits *int, seen map[reflect.Type]bool,
	fn func(reflect.StructField, reflect.Value, string) error,
) error {
	if seen[v.Type()] {
		return nil
	}
	seen[v.Type()] = true
	defer delete(seen, v.Type())
	for f, fv := range v.Fields() {
		if !f.IsExported() {
			continue
		}
		target, alloc := structTarget(fv)
		seg := camelToSnake(jsonName(f))
		if f.Anonymous && target.Kind() == reflect.Struct {
			seg = path
		} else if path != "" {
			seg = path + "_" + seg
		}
		if target.Kind() == reflect.Struct && (f.Anonymous || target.NumField() > 0 && !isText(target)) {
			before := *hits
			if err := walk(target, seg, hits, seen, fn); err != nil {
				return err
			}
			if alloc && *hits > before {
				fv.Set(target.Addr())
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
	if fv.Kind() == reflect.Pointer {
		elem := reflect.New(fv.Type().Elem())
		if err := setScalar(elem.Elem(), s, name); err != nil {
			return err
		}
		fv.Set(elem)
		return nil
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

var safeEnv = regexp.MustCompile("^[A-Za-z0-9_-]+$")
