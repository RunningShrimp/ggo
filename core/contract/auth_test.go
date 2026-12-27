package contract_test

import (
	"context"
	"github.com/RunningShrimp/ggo/core/contract"
	"net/http"
	"net/http/httptest"
	"testing"
)

type captureAuth struct{ got contract.Credentials }

func (a *captureAuth) Authenticate(_ context.Context, c contract.Credentials) (contract.Principal, error) {
	a.got = c
	return contract.Principal{Subject: "ok"}, nil
}
func (a *captureAuth) Verify(ctx context.Context, r *http.Request) (contract.Principal, error) {
	return contract.Principal{Subject: r.Header.Get("Authorization"), Tenant: r.Header.Get("X-Tenant")}, ctx.Err()
}
func TestAuthenticatorRejectsTypedNilAndPreservesMetadata(t *testing.T) {
	var v *captureAuth
	if contract.HTTPAuthAdapter(v) != nil || contract.AuthenticatorToHTTP(v, "") != nil || contract.HTTPAuthAdapter(nil) != nil || contract.AuthenticatorToHTTP(nil, "") != nil {
		t.Fatal("nil verifier accepted")
	}
	v = &captureAuth{}
	r := httptest.NewRequest("GET", "https://service/", nil)
	r.Header.Set("Authorization", "BeArEr value")
	r.Header.Add("X-Tenant", "a")
	r.Header.Add("X-Tenant", "b")
	if _, err := contract.AuthenticatorToHTTP(v, "").Verify(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	c := v.got
	if c.Scheme != "bearer" || c.Token != "value" || c.Get("X-Tenant") != "a" || c.TLS != r.TLS || c.RemoteAddr != r.RemoteAddr || len(c.Metadata["x-tenant"]) != 2 {
		t.Fatal("missing credential metadata")
	}
	p, err := contract.HTTPAuthAdapter(v).Authenticate(t.Context(), c)
	if err != nil || p.Subject != "BeArEr value" || p.Tenant != "a" {
		t.Fatalf("legacy bridge: %v %v", p, err)
	}
	c.Metadata["x-tenant"][0] = "changed"
	if r.Header.Get("X-Tenant") != "a" {
		t.Fatal("request headers aliased")
	}
}
