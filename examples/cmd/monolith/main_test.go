package main

import "testing"

func TestResolveSecret(t *testing.T) {
	if _, err := resolveSecret("MONOLITH_API_KEY", "", demoAPIKey, false); err == nil {
		t.Fatal("expected missing secret to fail closed without --demo")
	}
	got, err := resolveSecret("MONOLITH_API_KEY", "", demoAPIKey, true)
	if err != nil || got != demoAPIKey {
		t.Fatalf("demo fallback = (%q, %v), want (%q, nil)", got, err, demoAPIKey)
	}
	got, err = resolveSecret("MONOLITH_API_KEY", "prod-secret", demoAPIKey, false)
	if err != nil || got != "prod-secret" {
		t.Fatalf("env secret = (%q, %v), want (prod-secret, nil)", got, err)
	}
}
