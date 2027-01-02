// Package obs provides structured slog logging with redaction and a RoleAdmin AdminServer.
package obs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
)

// LoggerOption configures a structured logger returned by NewLogger.
type LoggerOption func(*loggerCfg) error

type loggerCfg struct {
	service, env string
	level        *slog.Level
	levelVar     *slog.LevelVar
	writer       io.Writer
	extractor    spi.TraceExtractor
	extraKeys    []string
}

// WithServiceName sets the required "service" attribute on emitted records.
func WithServiceName(v string) LoggerOption {
	return contract.CheckedOption(v != "", "obs: empty service", func(c *loggerCfg) { c.service = v })
}

// WithEnv sets the deployment environment ("dev" uses TextHandler; others use JSONHandler).
func WithEnv(v string) LoggerOption {
	return contract.CheckedOption(true, "", func(c *loggerCfg) { c.env = v })
}

// WithLevel sets the initial log level when WithLevelVar is not supplied.
// If WithLevelVar is also provided, the caller's LevelVar takes precedence and
// is never mutated by WithLevel.
func WithLevel(l slog.Level) LoggerOption {
	return contract.CheckedOption(true, "", func(c *loggerCfg) { c.level = &l })
}

// WithLevelVar attaches a caller-owned LevelVar for dynamic level changes.
// When combined with WithLevel, this LevelVar takes precedence without being
// overwritten.
func WithLevelVar(lv *slog.LevelVar) LoggerOption {
	return contract.CheckedOption(lv != nil, "obs: nil LevelVar", func(c *loggerCfg) { c.levelVar = lv })
}

// WithWriter sets the destination writer. Nil and typed-nil writers are rejected.
func WithWriter(w io.Writer) LoggerOption {
	return contract.CheckedOption(!contract.IsNil(w), "obs: nil writer", func(c *loggerCfg) { c.writer = w })
}

// WithTraceExtractor injects a callback returning (traceID, spanID) from ctx.
func WithTraceExtractor(fn spi.TraceExtractor) LoggerOption {
	return contract.CheckedOption(true, "", func(c *loggerCfg) { c.extractor = fn })
}

// WithSensitiveKeys adds extra key names redacted during log scrubbing.
// Matching ignores case, underscores, and hyphens.
func WithSensitiveKeys(keys ...string) LoggerOption {
	return contract.CheckedOption(true, "", func(c *loggerCfg) { c.extraKeys = append(c.extraKeys, keys...) })
}

// NewLogger constructs a structured slog.Logger with recursive secret redaction
// and trace/request ID injection. If both WithLevel and WithLevelVar are set,
// WithLevelVar takes precedence so caller-managed level state is not clobbered.
func NewLogger(opts ...LoggerOption) (*slog.Logger, error) {
	c := loggerCfg{writer: os.Stdout, env: "prod"}
	if err := contract.ApplyOptions(&c, opts, "obs: nil option"); err != nil {
		return nil, err
	}
	if c.service == "" {
		return nil, errors.New("obs: service required")
	}
	if c.levelVar == nil {
		c.levelVar = new(slog.LevelVar)
		if c.level != nil {
			c.levelVar.Set(*c.level)
		}
	}
	ho := &slog.HandlerOptions{
		Level: c.levelVar,
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			return scrubAttr(groups, a, c.extraKeys)
		},
	}
	var inner slog.Handler = slog.NewJSONHandler(c.writer, ho)
	if c.env == "dev" {
		inner = slog.NewTextHandler(c.writer, ho)
	}
	return slog.New(traceHandler{inner, c.extractor}).With("service", c.service, "env", c.env), nil
}

type traceHandler struct {
	slog.Handler
	extractor spi.TraceExtractor
}

func (h traceHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return traceHandler{h.Handler.WithAttrs(as), h.extractor}
}

func (h traceHandler) WithGroup(name string) slog.Handler {
	return traceHandler{h.Handler.WithGroup(name), h.extractor}
}

func (h traceHandler) Handle(ctx context.Context, r slog.Record) error {
	r = r.Clone()
	var tid, sid string
	if h.extractor != nil {
		tid, sid = h.extractor(ctx)
	}
	if tid = cmp.Or(tid, contract.TraceIDFromContext(ctx)); tid != "" {
		r.AddAttrs(slog.String("trace_id", tid))
		if sid != "" {
			r.AddAttrs(slog.String("span_id", sid))
		}
	}
	if rid := contract.RequestIDFromContext(ctx); rid != "" {
		r.AddAttrs(slog.String("request_id", rid))
	}
	return h.Handler.Handle(ctx, r)
}

var (
	keyReplacer   = strings.NewReplacer("_", "", "-", "")
	sensitiveKeys = []string{
		"password", "passwd", "secret", "token", "apikey", "dsn",
		"authorization", "cookie", "privatekey", "credential",
		"creditcard", "idcard",
	}
	credentialValue = regexp.MustCompile(
		`(?i)(?:bearer|basic)[[:space:]]+|` +
			`(?:authorization|cookie|password|passwd|secret|credential|token|api[-_]?key|private[-_]?key)` +
			`["']?[[:space:]]*[:=]|` +
			`://[^:/[:space:]@]*:[^/[:space:]@]+@|` +
			`[^:/[:space:]@]+:[^/[:space:]@]+@(?:tcp|unix|udp)\(|` +
			`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`,
	)
)

type seenKey struct {
	ptr  uintptr
	typ  reflect.Type
	size int
	cap  int
}

func normalizeKey(s string) string {
	return strings.ToLower(keyReplacer.Replace(s))
}

func isSensitive(key string, extra []string) bool {
	k := normalizeKey(key)
	if k == "" {
		return false
	}
	if slices.ContainsFunc(sensitiveKeys, func(s string) bool { return strings.Contains(k, s) }) {
		return true
	}
	return slices.ContainsFunc(extra, func(s string) bool {
		ns := normalizeKey(s)
		return ns != "" && ns == k
	})
}

func isSensitiveVal(v string) bool { return credentialValue.MatchString(v) }

func maybeRedact(s string, v any) any {
	if isSensitiveVal(s) {
		return "[REDACTED]"
	}
	return v
}

func maybeRedactChanged(s string, orig any) (any, bool) {
	if isSensitiveVal(s) {
		return "[REDACTED]", true
	}
	return orig, false
}

func scrubAttr(groups []string, a slog.Attr, extra []string) slog.Attr {
	if isSensitive(a.Key, extra) || slices.ContainsFunc(groups, func(k string) bool { return isSensitive(k, extra) }) {
		return slog.String(a.Key, "[REDACTED]")
	}
	val := a.Value
	resolved := false
	if val.Kind() == slog.KindLogValuer {
		val = val.Resolve()
		resolved = true
	}
	switch val.Kind() {
	case slog.KindString:
		if s := val.String(); isSensitiveVal(s) {
			return slog.String(a.Key, "[REDACTED]")
		}
		if resolved {
			return slog.Attr{Key: a.Key, Value: val}
		}
		return a
	case slog.KindGroup:
		subGroups := groups
		if a.Key != "" {
			subGroups = append(groups[:len(groups):len(groups)], a.Key)
		}
		attrs := val.Group()
		cp := make([]slog.Attr, len(attrs))
		for i, sub := range attrs {
			cp[i] = scrubAttr(subGroups, sub, extra)
		}
		return slog.Attr{Key: a.Key, Value: slog.GroupValue(cp...)}
	case slog.KindAny:
		res, ch := scrubValue(val.Any(), extra, map[seenKey]bool{})
		if ch || resolved {
			return slog.Any(a.Key, res)
		}
		return a
	default:
		if resolved {
			return slog.Attr{Key: a.Key, Value: val}
		}
		return a
	}
}

func scrubGroupAttrs(attrs []slog.Attr, extra []string, seen map[seenKey]bool) map[string]any {
	cp := make(map[string]any, len(attrs))
	for _, sub := range attrs {
		if isSensitive(sub.Key, extra) {
			cp[sub.Key] = "[REDACTED]"
			continue
		}
		v := sub.Value.Resolve()
		switch v.Kind() {
		case slog.KindGroup:
			cp[sub.Key] = scrubGroupAttrs(v.Group(), extra, seen)
		case slog.KindString:
			s := v.String()
			cp[sub.Key] = maybeRedact(s, s)
		case slog.KindAny:
			cp[sub.Key], _ = scrubValue(v.Any(), extra, seen)
		default:
			cp[sub.Key] = v.Any()
		}
	}
	return cp
}

func hasExportedFields(rt reflect.Type) bool {
	for rt.Kind() == reflect.Pointer {
		rt = rt.Elem()
	}
	if rt.Kind() != reflect.Struct {
		return false
	}
	for i := range rt.NumField() {
		if rt.Field(i).IsExported() {
			return true
		}
	}
	return false
}

func scrubJSONMarshaler(jm json.Marshaler, extra []string, seen map[seenKey]bool) any {
	b, err := jm.MarshalJSON()
	if err != nil {
		return "[REDACTED]"
	}
	var decoded any
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.UseNumber()
	if err := dec.Decode(&decoded); err != nil {
		s := string(b)
		return maybeRedact(s, s)
	}
	res, _ := scrubValue(decoded, extra, seen)
	return res
}

func scrubValue(v any, extra []string, seen map[seenKey]bool) (any, bool) {
	if v == nil {
		return nil, false
	}
	if lv, ok := v.(slog.LogValuer); ok && !contract.IsNil(lv) {
		sv := lv.LogValue().Resolve()
		switch sv.Kind() {
		case slog.KindGroup:
			return scrubGroupAttrs(sv.Group(), extra, seen), true
		case slog.KindString:
			s := sv.String()
			return maybeRedact(s, s), true
		case slog.KindAny:
			res, _ := scrubValue(sv.Any(), extra, seen)
			return res, true
		default:
			return sv.Any(), true
		}
	}
	switch tv := v.(type) {
	case string:
		return maybeRedactChanged(tv, tv)
	case []byte:
		return maybeRedactChanged(string(tv), tv)
	case json.Marshaler:
		if !contract.IsNil(tv) {
			return scrubJSONMarshaler(tv, extra, seen), true
		}
		return v, false
	case error:
		if !contract.IsNil(tv) {
			s := tv.Error()
			return maybeRedact(s, s), true
		}
		return v, false
	case fmt.Stringer:
		if !contract.IsNil(tv) {
			s := tv.String()
			if isSensitiveVal(s) {
				return "[REDACTED]", true
			}
			rv := reflect.ValueOf(v)
			base := rv.Type()
			for base.Kind() == reflect.Pointer {
				base = base.Elem()
			}
			if base.Kind() == reflect.Struct && !hasExportedFields(rv.Type()) {
				return s, true
			}
			res, ch := scrubReflect(rv, v, extra, seen)
			if ch {
				return res, true
			}
			if base.Kind() == reflect.Struct {
				return s, true
			}
			return res, false
		}
		return v, false
	}
	return scrubReflect(reflect.ValueOf(v), v, extra, seen)
}

func scrubReflect(rv reflect.Value, orig any, extra []string, seen map[seenKey]bool) (any, bool) {
	switch rv.Kind() {
	case reflect.String:
		return maybeRedactChanged(rv.String(), orig)
	case reflect.Pointer:
		if rv.IsNil() {
			return orig, false
		}
		sk := seenKey{ptr: rv.Pointer(), typ: rv.Type()}
		if seen[sk] {
			return "<cycle>", true
		}
		seen[sk] = true
		defer delete(seen, sk)
		elem := rv.Elem()
		if !elem.CanInterface() {
			return orig, false
		}
		if res, changed := scrubValue(elem.Interface(), extra, seen); changed {
			return res, true
		}
		return orig, false
	case reflect.Interface:
		if rv.IsNil() {
			return orig, false
		}
		return scrubValue(rv.Elem().Interface(), extra, seen)
	case reflect.Slice:
		if rv.IsNil() {
			return orig, false
		}
		if rv.Type().Elem() == reflect.TypeFor[byte]() {
			return maybeRedactChanged(string(rv.Bytes()), orig)
		}
		if rv.Len() == 0 {
			return orig, false
		}
		sk := seenKey{ptr: rv.Pointer(), typ: rv.Type(), size: rv.Len(), cap: rv.Cap()}
		if seen[sk] {
			return "<cycle>", true
		}
		seen[sk] = true
		defer delete(seen, sk)
		return scrubSeq(rv, orig, extra, seen)
	case reflect.Array:
		if rv.Len() == 0 {
			return orig, false
		}
		return scrubSeq(rv, orig, extra, seen)
	case reflect.Map:
		if rv.IsNil() {
			return orig, false
		}
		sk := seenKey{ptr: rv.Pointer(), typ: rv.Type()}
		if seen[sk] {
			return "<cycle>", true
		}
		seen[sk] = true
		defer delete(seen, sk)
		cp := make(map[string]any, rv.Len())
		changed := false
		for it := rv.MapRange(); it.Next(); {
			k := fmt.Sprint(it.Key().Interface())
			if isSensitive(k, extra) {
				cp[k] = "[REDACTED]"
				changed = true
				continue
			}
			val := it.Value()
			if !val.CanInterface() {
				continue
			}
			res, ch := scrubValue(val.Interface(), extra, seen)
			cp[k] = res
			if ch {
				changed = true
			}
		}
		if !changed {
			return orig, false
		}
		return cp, true
	case reflect.Struct:
		return scrubStruct(rv, orig, extra, seen)
	default:
		return orig, false
	}
}

func scrubSeq(rv reflect.Value, orig any, extra []string, seen map[seenKey]bool) (any, bool) {
	var cp []any
	for i := range rv.Len() {
		elem := rv.Index(i)
		if !elem.CanInterface() {
			continue
		}
		res, changed := scrubValue(elem.Interface(), extra, seen)
		if changed && cp == nil {
			cp = make([]any, rv.Len())
			for j := range i {
				cp[j] = rv.Index(j).Interface()
			}
		}
		if cp != nil {
			cp[i] = res
		}
	}
	if cp == nil {
		return orig, false
	}
	return cp, true
}

func scrubStruct(rv reflect.Value, orig any, extra []string, seen map[seenKey]bool) (any, bool) {
	type fieldEntry struct {
		name string
		val  any
	}
	rt := rv.Type()
	cp := make(map[string]any)
	var outer []fieldEntry
	changed := false
	for i := range rt.NumField() {
		f := rt.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := f.Tag.Get("json")
		if tag == "-" {
			changed = true
			continue
		}
		name := f.Name
		if n, _, _ := strings.Cut(tag, ","); n != "" && n != "-" {
			name = n
		}
		if isSensitive(f.Name, extra) || isSensitive(name, extra) {
			outer = append(outer, fieldEntry{name: name, val: "[REDACTED]"})
			changed = true
			continue
		}
		fv := rv.Field(i)
		if !fv.CanInterface() {
			continue
		}
		res, ch := scrubValue(fv.Interface(), extra, seen)
		if ch {
			changed = true
		}
		if f.Anonymous {
			if sub, ok := res.(map[string]any); ok {
				for k, sv := range sub {
					cp[k] = sv
				}
				continue
			}
		}
		outer = append(outer, fieldEntry{name: name, val: res})
	}
	if !changed {
		return orig, false
	}
	for _, entry := range outer {
		cp[entry.name] = entry.val
	}
	return cp, true
}
