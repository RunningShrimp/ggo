package main

import (
	"strings"
	"testing"
)

// TestRuoYiJWTSecretPolicy 回归 D-SEC-02：JWT 密钥准入必须 fail-closed。
// 未提供密钥时不得静默回退内置演示密钥；演示密钥仅在显式 --demo 下可用；
// 显式提供的密钥过短必须报错（即使处于演示模式）。
func TestRuoYiJWTSecretPolicy(t *testing.T) {
	t.Parallel()
	const longSecret = "prod-secret-with-entropy-0123456789"

	t.Run("explicit_long_secret_passthrough", func(t *testing.T) {
		got, err := resolveJWTSecret(longSecret, false)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != longSecret {
			t.Fatalf("secret altered: got %q", got)
		}
	})

	t.Run("explicit_short_secret_rejected_even_in_demo", func(t *testing.T) {
		for _, demo := range []bool{false, true} {
			got, err := resolveJWTSecret("short", demo)
			if err == nil {
				t.Fatalf("demo=%v: expected error for short explicit secret, got secret %q", demo, got)
			}
			if !strings.Contains(err.Error(), "16") {
				t.Fatalf("demo=%v: error should mention the 16-byte minimum, got: %v", demo, err)
			}
		}
	})

	t.Run("empty_requires_demo_flag", func(t *testing.T) {
		got, err := resolveJWTSecret("", false)
		if err == nil {
			t.Fatalf("expected fail-closed error for missing secret, got secret %q", got)
		}
		if !strings.Contains(err.Error(), "--demo") || !strings.Contains(err.Error(), "--jwt-secret") {
			t.Fatalf("error should point at --jwt-secret / --demo, got: %v", err)
		}
	})

	t.Run("empty_with_demo_flag_uses_builtin_demo_secret", func(t *testing.T) {
		got, err := resolveJWTSecret("", true)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != demoJWTSecret {
			t.Fatalf("expected built-in demo secret, got %q", got)
		}
		if len(got) < 16 {
			t.Fatalf("demo secret shorter than 16 bytes")
		}
	})
}
