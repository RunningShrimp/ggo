package main

import (
	"testing"

	"github.com/RunningShrimp/ggo/kit/config"
)

func TestEvalT08Config(t *testing.T) {
	t.Setenv("GGO_ORDER_LISTEN_ADDR", "127.0.0.1:18099")
	t.Setenv("GGO_ORDER_DEMO_API_KEY", "demo-secret-value-42")

	cfg, err := loadOrderConfig()
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	if cfg.ListenAddr != "127.0.0.1:18099" {
		t.Fatalf("listen addr = %q", cfg.ListenAddr)
	}
	if cfg.DemoAPIKey != "demo-secret-value-42" {
		t.Fatalf("demo api key = %q", cfg.DemoAPIKey)
	}

	// secret 标签字段必须脱敏；普通字段保持明文。
	red := config.Redact(cfg)
	if red["demo_api_key"] != "***REDACTED***" {
		t.Fatalf("demo_api_key must be redacted, got %v", red["demo_api_key"])
	}
	if red["listen_addr"] != "127.0.0.1:18099" {
		t.Fatalf("listen_addr must stay plain, got %v", red["listen_addr"])
	}

	// 未配置监听地址时回缺省值，buildServer 可完整装配。
	t.Setenv("GGO_ORDER_LISTEN_ADDR", "")
	if _, _, err := buildServer(); err != nil {
		t.Fatalf("buildServer: %v", err)
	}
}
