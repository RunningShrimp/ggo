// Package obs provides structured slog logging with redaction and a RoleAdmin AdminServer.
package obs

import (
	"context"
	"errors"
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

type LoggerOption func(*loggerCfg) error
type loggerCfg struct {
	service, env string
	levelVar     *slog.LevelVar
	writer       io.Writer
	extractor    spi.TraceExtractor
	extraKeys    []string
}

func WithServiceName(v string) LoggerOption {
	return contract.CheckedOption(v != "", "obs: empty service", func(c *loggerCfg) { c.service = v })
}
func WithEnv(v string) LoggerOption {
	return contract.CheckedOption(true, "", func(c *loggerCfg) { c.env = v })
}
func WithLevel(l slog.Level) LoggerOption {
	return contract.CheckedOption(true, "", func(c *loggerCfg) { c.levelVar.Set(l) })
}
func WithLevelVar(lv *slog.LevelVar) LoggerOption {
	return contract.CheckedOption(lv != nil, "obs: nil LevelVar", func(c *loggerCfg) { c.levelVar = lv })
}
func WithWriter(w io.Writer) LoggerOption {
	return contract.CheckedOption(w != nil, "obs: nil writer", func(c *loggerCfg) { c.writer = w })
}
func WithTraceExtractor(fn spi.TraceExtractor) LoggerOption {
	return contract.CheckedOption(true, "", func(c *loggerCfg) { c.extractor = fn })
}
func WithSensitiveKeys(keys ...string) LoggerOption {
	return contract.CheckedOption(true, "", func(c *loggerCfg) { c.extraKeys = append(c.extraKeys, keys...) })
}

func NewLogger(opts ...LoggerOption) (*slog.Logger, error) {
	c := loggerCfg{levelVar: new(slog.LevelVar), writer: os.Stdout, env: "prod"}
	if err := contract.ApplyOptions(&c, opts, "obs: nil option"); err != nil {
		return nil, err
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
	if h.extractor != nil {
		if tid, sid := h.extractor(ctx); tid != "" {
			r.AddAttrs(slog.String("trace_id", tid), slog.String("span_id", sid))
		}
	} else if tid := contract.TraceIDFromContext(ctx); tid != "" {
		r.AddAttrs(slog.String("trace_id", tid))
	} else if rid := contract.RequestIDFromContext(ctx); rid != "" {
		r.AddAttrs(slog.String("request_id", rid))
	}
	return h.Handler.Handle(ctx, r)
}

func isSensitive(key string, extra []string) bool {
	k := strings.ToLower(key)
	keys := []string{"password", "passwd", "secret", "token", "api_key", "apikey", "api-key", "authorization", "cookie", "private_key", "credential", "credit_card", "id_card"}
	return slices.ContainsFunc(keys, func(s string) bool { return strings.Contains(k, s) }) ||
		slices.ContainsFunc(extra, func(s string) bool { return strings.EqualFold(key, s) })
}

var credentialValue = regexp.MustCompile("(?i)bearer[[:space:]]+|(?:authorization|cookie|password|passwd|secret|credential|token|api[-_]?key)[[:space:]]*[:=]")

func isSensitiveVal(v string) bool { return credentialValue.MatchString(v) }
func scrubAttr(groups []string, a slog.Attr, extra []string) slog.Attr {
	if isSensitive(a.Key, extra) || slices.ContainsFunc(groups, func(k string) bool { return isSensitive(k, extra) }) {
		return slog.String(a.Key, "[REDACTED]")
	}
	if a.Value.Kind() == slog.KindAny || a.Value.Kind() == slog.KindString {
		return slog.Any(a.Key, scrubAny(a.Key, a.Value.Any(), extra, map[uintptr]bool{}))
	}
	return a
}
func scrubAny(key string, v any, extra []string, seen map[uintptr]bool) any {
	if isSensitive(key, extra) {
		return "[REDACTED]"
	}
	switch tv := v.(type) {
	case string:
		if isSensitiveVal(tv) {
			return "[REDACTED]"
		}
	case map[string]string:
		cp := make(map[string]string, len(tv))
		for k, x := range tv {
			cp[k] = scrubAny(k, x, extra, seen).(string)
		}
		return cp
	case map[string]any, []any:
		ptr := reflect.ValueOf(tv).Pointer()
		if seen[ptr] {
			return "<cycle>"
		}
		seen[ptr] = true
		defer delete(seen, ptr)
		if items, ok := tv.([]any); ok {
			cp := make([]any, len(items))
			for i, x := range items {
				cp[i] = scrubAny("", x, extra, seen)
			}
			return cp
		}
		cp := map[string]any{}
		for k, x := range tv.(map[string]any) {
			cp[k] = scrubAny(k, x, extra, seen)
		}
		return cp
	}
	return v
}
