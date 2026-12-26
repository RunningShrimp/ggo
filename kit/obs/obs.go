// Package obs provides structured slog logging with redaction and a RoleAdmin AdminServer.
package obs

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"slices"
	"strings"

	"github.com/RunningShrimp/ggo/core/httpx"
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
	ho := &slog.HandlerOptions{Level: c.levelVar, ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr { return scrubAttr(a, c.extraKeys) }}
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
	} else if tid := httpx.TraceIDFromContext(ctx); tid != "" {
		r.AddAttrs(slog.String("trace_id", tid))
	} else if rid := httpx.RequestIDFromContext(ctx); rid != "" {
		r.AddAttrs(slog.String("request_id", rid))
	}
	return h.inner.Handle(ctx, r)
}

func isSensitive(key string, extra []string) bool {
	k := strings.ToLower(key)
	switch k {
	case "password", "token", "authorization", "secret", "credit_card", "id_card", "api_key":
		return true
	}
	return slices.Contains(extra, k)
}
func scrubAttr(a slog.Attr, extra []string) slog.Attr {
	if isSensitive(a.Key, extra) {
		return slog.String(a.Key, "[REDACTED]")
	}
	if a.Value.Kind() == slog.KindGroup {
		gs := a.Value.Group()
		out := make([]any, len(gs))
		for i, g := range gs {
			out[i] = scrubAttr(g, extra)
		}
		return slog.Group(a.Key, out...)
	}
	if a.Value.Kind() == slog.KindAny {
		if v, ok := scrubAny(a.Value.Any(), extra); ok {
			return slog.Any(a.Key, v)
		}
	}
	return a
}
func scrubAny(v any, extra []string) (any, bool) {
	switch tv := v.(type) {
	case map[string]any:
		cp := make(map[string]any, len(tv))
		for k, val := range tv {
			if isSensitive(k, extra) {
				cp[k] = "[REDACTED]"
			} else if nv, ok := scrubAny(val, extra); ok {
				cp[k] = nv
			} else {
				cp[k] = val
			}
		}
		return cp, true
	case []any:
		cp := make([]any, len(tv))
		for i, val := range tv {
			if nv, ok := scrubAny(val, extra); ok {
				cp[i] = nv
			} else {
				cp[i] = val
			}
		}
		return cp, true
	}
	return v, false
}
