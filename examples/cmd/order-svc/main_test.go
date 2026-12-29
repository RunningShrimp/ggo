package main

import "testing"

func TestResolveAPIKey(t *testing.T) {
	if _, err := resolveAPIKey("", false); err == nil {
		t.Fatal("expected missing ORDER_SVC_API_KEY to fail closed without --demo")
	}
	got, err := resolveAPIKey("", true)
	if err != nil || got != demoAPIKey {
		t.Fatalf("demo fallback = (%q, %v), want (%q, nil)", got, err, demoAPIKey)
	}
	got, err = resolveAPIKey("prod-key", false)
	if err != nil || got != "prod-key" {
		t.Fatalf("env key = (%q, %v), want (prod-key, nil)", got, err)
	}
}

func TestResolveNATSURL(t *testing.T) {
	if _, err := resolveNATSURL("", false); err == nil {
		t.Fatal("expected missing NATS_URL to fail closed without --demo")
	}
	if got, err := resolveNATSURL("", true); err != nil || got != "" {
		t.Fatalf("demo fallback = (%q, %v), want (\"\", nil)", got, err)
	}
	if got, err := resolveNATSURL("nats://127.0.0.1:4222", false); err != nil || got != "nats://127.0.0.1:4222" {
		t.Fatalf("env URL = (%q, %v), want (nats://127.0.0.1:4222, nil)", got, err)
	}
}
