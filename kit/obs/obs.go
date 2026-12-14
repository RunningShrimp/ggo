// Package obs 提供五信号可观测引擎的 stdlib 实现：结构化日志（slog +
// 脱敏 + trace 关联）、低基数 Prometheus 文本指标、W3C traceparent 传播
// 与独立管理面（docs/design/02 §2）。
package obs

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"
)

// ObsConfig 是 NewLogger 构造配置（构造期 Fail-Fast）。
type ObsConfig struct {
	// ServiceName 写入每条日志的 service 属性（必填）。
	ServiceName string
	// Env 为 "dev" 时用可读文本 handler；其余值用 JSON（生产默认）。
	Env string
	// Level 缺省 slog.LevelInfo。
	Level slog.Level
	// Writer 缺省 os.Stdout。
	Writer interface {
		Write([]byte) (int, error)
	}
	// Now 供测试注入。
	Now func() time.Time
}

// sensitiveKeys 是 ReplaceAttr 拦截的敏感键名（docs/design/02 §2.1）。
var sensitiveKeys = map[string]bool{
	"password": true, "token": true, "authorization": true,
	"secret": true, "credit_card": true, "id_card": true,
}

// traceHandler 包装 slog.Handler：从 ctx 提取 trace_id/span_id/request_id
// 注入每条记录（业务侧只需 slog.InfoContext(ctx, ...)）。
type traceHandler struct {
	inner slog.Handler
}

func (h traceHandler) Enabled(ctx context.Context, l slog.Level) bool {
	return h.inner.Enabled(ctx, l)
}

func (h traceHandler) Handle(ctx context.Context, r slog.Record) error {
	if sc := spanFromContext(ctx); sc != nil {
		if sc.TraceID != "" {
			r.AddAttrs(slog.String("trace_id", sc.TraceID), slog.String("span_id", sc.SpanID))
		}
	} else if id := requestIDFrom(ctx); id != "" {
		r.AddAttrs(slog.String("request_id", id))
	}
	return h.inner.Handle(ctx, r)
}

func (h traceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return traceHandler{inner: h.inner.WithAttrs(attrs)}
}

func (h traceHandler) WithGroup(name string) slog.Handler {
	return traceHandler{inner: h.inner.WithGroup(name)}
}

// scrubAttrs 拦截敏感键：命中即替换为 "[REDACTED]"。
func scrubAttr(groups []string, a slog.Attr) slog.Attr {
	key := strings.ToLower(a.Key)
	if sensitiveKeys[key] {
		return slog.Attr{Key: a.Key, Value: slog.StringValue("[REDACTED]")}
	}
	return a
}

// NewLogger 按配置构造关联 trace 与脱敏的 slog.Logger。
func NewLogger(opts ...LoggerOption) (*slog.Logger, error) {
	var cfg ObsConfig
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.ServiceName == "" {
		return nil, fmt.Errorf("obs: ServiceName is required")
	}
	w := cfg.Writer
	if w == nil {
		w = os.Stdout
	}
	var inner slog.Handler
	hopts := &slog.HandlerOptions{
		Level:       &cfg.Level,
		ReplaceAttr: scrubAttr,
	}
	if cfg.Env == "dev" {
		inner = slog.NewTextHandler(w, hopts)
	} else {
		inner = slog.NewJSONHandler(w, hopts)
	}
	h := traceHandler{inner: inner}
	base := []slog.Attr{slog.String("service", cfg.ServiceName), slog.String("env", orDefault(cfg.Env, "prod"))}
	logger := slog.New(h).With(toAny(base)...)
	return logger, nil
}

func toAny(attrs []slog.Attr) []any {
	out := make([]any, len(attrs))
	for i, a := range attrs {
		out[i] = a
	}
	return out
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}
