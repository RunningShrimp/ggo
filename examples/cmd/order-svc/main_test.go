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
