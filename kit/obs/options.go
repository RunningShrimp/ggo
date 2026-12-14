package obs

import (
	"log/slog"
	"time"

	"github.com/ggo-framework/ggo/core"
)

// LoggerOption 定制 ObsConfig。
type LoggerOption func(*ObsConfig)

// WithServiceName 设置每条日志的 service 属性。
func WithServiceName(name string) LoggerOption { return func(c *ObsConfig) { c.ServiceName = name } }

// WithEnv 设置环境标识（"dev" 用文本 handler，其余 JSON）。
func WithEnv(env string) LoggerOption { return func(c *ObsConfig) { c.Env = env } }

// WithLevel 设置日志级别。
func WithLevel(l slog.Level) LoggerOption { return func(c *ObsConfig) { c.Level = l } }

// WithWriter 设置日志输出目标。
func WithWriter(w interface{ Write([]byte) (int, error) }) LoggerOption {
	return func(c *ObsConfig) { c.Writer = w }
}

// WithNow 注入时钟（测试用）。
func WithNow(now func() time.Time) LoggerOption { return func(c *ObsConfig) { c.Now = now } }

// AdminOption 定制 AdminConfig。
type AdminOption func(*AdminConfig)

// WithAddr 设置监听地址。
func WithAddr(addr string) AdminOption { return func(c *AdminConfig) { c.Addr = addr } }

// WithCheckers 设置 /readyz 探针集。
func WithCheckers(cs map[string]core.HealthChecker) AdminOption {
	return func(c *AdminConfig) { c.Checkers = cs }
}

// WithRegistry 设置 /metrics 注册表。
func WithRegistry(r *Registry) AdminOption { return func(c *AdminConfig) { c.Registry = r } }

// WithLogger 设置管理面日志器。
func WithLogger(l *slog.Logger) AdminOption { return func(c *AdminConfig) { c.Logger = l } }

// WithPprofEnabled 显式设置 pprof 开关。
func WithPprofEnabled(on bool) AdminOption {
	return func(c *AdminConfig) { v := on; c.PprofEnabled = &v }
}
