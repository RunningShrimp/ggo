package corpdemo

import (
	"context"
	"strings"
	"testing"
)

func TestClientLifecycleAndRedaction(t *testing.T) {
	if _, err := New(); err == nil {
		t.Fatal("expected error when token missing")
	}
	c, err := New(WithEndpoint("https://sso.corp.example"), WithToken("super-secret-token-value"))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if err := c.Health(context.Background()); err == nil {
		t.Fatal("expected unhealthy before OnStart")
	}
	if err := c.OnStart(context.Background()); err != nil {
		t.Fatalf("OnStart: %v", err)
	}
	if err := c.Health(context.Background()); err != nil {
		t.Fatalf("Health after OnStart: %v", err)
	}
	redacted := c.RedactedConfig()
	if got, _ := redacted["token"].(string); strings.Contains(got, "super-secret") {
		t.Fatalf("token leaked in RedactedConfig: %+v", redacted)
	}
	if err := c.OnStop(context.Background()); err != nil {
		t.Fatalf("OnStop: %v", err)
	}
	if err := c.Health(context.Background()); err == nil {
		t.Fatal("expected unhealthy after OnStop")
	}
}
