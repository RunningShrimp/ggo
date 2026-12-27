// Package obs provides structured slog logging with redaction and a RoleAdmin AdminServer.
package obs

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"reflect"
	"slices"
	"strings"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/core/spi"
)

type LoggerOption func(*loggerCfg) error
type loggerCfg struct {
	service, env string
	levelVar     *slog.LevelVar
	writer       io.Writer
	extractor    spi.TraceExtractor
	extraKeys    []string
}

func lopt(ok bool, msg string, fn func(*loggerCfg)) LoggerOption {
	return func(c *loggerCfg) error {
		if !ok {
			return errors.New(msg)
		}
		fn(c)
		return nil
	}
}
func WithServiceName(v string) LoggerOption {
	return lopt(v != "", "obs: empty service", func(c *loggerCfg) { c.service = v })
}
func WithEnv(v string) LoggerOption { return lopt(true, "", func(c *loggerCfg) { c.env = v }) }
func WithLevel(l slog.Level) LoggerOption {
	return lopt(true, "", func(c *loggerCfg) { c.levelVar.Set(l) })
}
func WithLevelVar(lv *slog.LevelVar) LoggerOption {
	return lopt(lv != nil, "obs: nil LevelVar", func(c *loggerCfg) { c.levelVar = lv })
}
func WithWriter(w io.Writer) LoggerOption {
	return lopt(w != nil, "obs: nil writer", func(c *loggerCfg) { c.writer = w })
}
func WithTraceExtractor(fn spi.TraceExtractor) LoggerOption {
	return lopt(true, "", func(c *loggerCfg) { c.extractor = fn })
}
func WithSensitiveKeys(keys ...string) LoggerOption {
	return lopt(true, "", func(c *loggerCfg) {
		for _, k := range keys {
			c.extraKeys = append(c.extraKeys, strings.ToLower(k))
		}
	})
}

func NewLogger(opts ...LoggerOption) (*slog.Logger, error) {
	c := loggerCfg{levelVar: new(slog.LevelVar), writer: os.Stdout, env: "prod"}
	for _, o := range opts {
		if o == nil {
			return nil, errors.New("obs: nil option")
		}
		if err := o(&c); err != nil {
			return nil, err
		}
	}
	if c.service == "" {
		return nil, errors.New("obs: service required")
	}
	ho := &slog.HandlerOptions{Level: c.levelVar, ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr { return scrubAttr(groups, a, c.extraKeys) }}
	var inner slog.Handler = slog.NewJSONHandler(c.writer, ho)
	if c.env == "dev" {
		inner = slog.NewTextHandler(c.writer, ho)
	}
	return slog.New(traceHandler{inner, c.extractor}).With("service", c.service, "env", c.env), nil
}

type traceHandler struct {
	inner     slog.Handler
	extractor spi.TraceExtractor
}

func (h traceHandler) Enabled(ctx context.Context, l slog.Level) bool { return h.inner.Enabled(ctx, l) }
func (h traceHandler) WithAttrs(as []slog.Attr) slog.Handler {
	return traceHandler{h.inner.WithAttrs(as), h.extractor}
}
func (h traceHandler) WithGroup(name string) slog.Handler {
	return traceHandler{h.inner.WithGroup(name), h.extractor}
}
func (h traceHandler) Handle(ctx context.Context, r slog.Record) error {
	r = r.Clone()
	if h.extractor != nil {
		if tid, sid := h.extractor(ctx); tid != "" {
			r.AddAttrs(slog.String("trace_id", tid), slog.String("span_id", sid))
		}
	} else if tid := contract.TraceIDFromContext(ctx); tid != "" {
		r.AddAttrs(slog.String("trace_id", tid))
	} else if rid := contract.RequestIDFromContext(ctx); rid != "" {
		r.AddAttrs(slog.String("request_id", rid))
	}
	return h.inner.Handle(ctx, r)
}

func isSensitive(key string, extra []string) bool {
	k := strings.ToLower(key)
	for _, s := range []string{"password", "passwd", "secret", "token", "api_key", "apikey", "x-api-key", "authorization", "cookie", "private_key", "credential", "credit_card", "id_card"} {
		if strings.Contains(k, s) {
			return true
		}
	}
	return slices.Contains(extra, k)
}
func isSensitiveVal(v string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(v)), "bearer ")
}
func scrubAttr(groups []string, a slog.Attr, extra []string) slog.Attr {
	for _, g := range groups {
		if isSensitive(g, extra) {
			return slog.String(a.Key, "[REDACTED]")
		}
	}
	if isSensitive(a.Key, extra) {
		return slog.String(a.Key, "[REDACTED]")
	}
	switch a.Value.Kind() {
	case slog.KindString:
		if isSensitiveVal(a.Value.String()) {
			return slog.String(a.Key, "[REDACTED]")
		}
	case slog.KindGroup:
		gs := a.Value.Group()
		out := make([]any, len(gs))
		ng := append(slices.Clone(groups), a.Key)
		for i, g := range gs {
			out[i] = scrubAttr(ng, g, extra)
		}
		return slog.Group(a.Key, out...)
	case slog.KindAny:
		if v, ok := scrubAny(a.Value.Any(), extra, map[uintptr]bool{}); ok {
			return slog.Any(a.Key, v)
		}
	}
	return a
}
func scrubAny(v any, extra []string, seen map[uintptr]bool) (any, bool) {
	switch tv := v.(type) {
	case string:
		if isSensitiveVal(tv) {
			return "[REDACTED]", true
		}
	case map[string]any:
		ptr := reflect.ValueOf(tv).Pointer()
		if ptr != 0 && seen[ptr] {
			return "<cycle>", true
		}
		seen[ptr] = true
		defer delete(seen, ptr)
		cp := make(map[string]any, len(tv))
		for k, val := range tv {
			if isSensitive(k, extra) {
				cp[k] = "[REDACTED]"
			} else if nv, ok := scrubAny(val, extra, seen); ok {
				cp[k] = nv
			} else {
				cp[k] = val
			}
		}
		return cp, true
	case map[string]string:
		cp := make(map[string]string, len(tv))
		for k, val := range tv {
			if isSensitive(k, extra) || isSensitiveVal(val) {
				cp[k] = "[REDACTED]"
			} else {
				cp[k] = val
			}
		}
		return cp, true
	case []any:
		ptr := reflect.ValueOf(tv).Pointer()
		if ptr != 0 && len(tv) > 0 && seen[ptr] {
			return "<cycle>", true
		}
		seen[ptr] = true
		defer delete(seen, ptr)
		cp := make([]any, len(tv))
		for i, val := range tv {
			if nv, ok := scrubAny(val, extra, seen); ok {
				cp[i] = nv
			} else {
				cp[i] = val
			}
		}
		return cp, true
	}
	return v, false
}
