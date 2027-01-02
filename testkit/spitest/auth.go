package spitest

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
)

func cloneCredentials(c contract.Credentials) contract.Credentials {
	if c.Metadata != nil {
		md := make(map[string][]string, len(c.Metadata))
		for k, v := range c.Metadata {
			md[k] = slices.Clone(v)
		}
		c.Metadata = md
	}
	return c
}

func mutatePrincipal(p *contract.Principal) {
	if len(p.Roles) > 0 {
		p.Roles[0] = "spitest-mutated-role"
	} else {
		p.Roles = []string{"spitest-mutated-role"}
	}
	if p.Perms == nil {
		p.Perms = map[string]struct{}{}
	} else {
		for k := range p.Perms {
			delete(p.Perms, k)
			break
		}
	}
	p.Perms["spitest:mutated"] = struct{}{}
	if p.Claims == nil {
		p.Claims = map[string]any{}
	}
	p.Claims["spitest_mutated"] = true
	for k, v := range p.Claims {
		if m, ok := v.(map[string]any); ok {
			m["spitest_nested"] = true
		} else if s, ok := v.([]string); ok && len(s) > 0 {
			s[0] = "spitest-mutated"
		} else if k != "spitest_mutated" {
			p.Claims[k] = "spitest-overwritten"
		}
	}
}

func assertZeroPrincipal(t *testing.T, label string, p contract.Principal) {
	t.Helper()
	if p.Subject != "" || p.Tenant != "" || len(p.Roles) != 0 || len(p.Perms) != 0 || len(p.Claims) != 0 {
		t.Fatalf("%s leaked principal fields on error: %+v", label, p)
	}
}

// TestAuthenticator verifies fail-closed handling of missing, invalid, and
// canceled credentials, Principal clone isolation, and concurrent calls.
func TestAuthenticator(t *testing.T, factory func(t *testing.T) (contract.Authenticator, contract.Credentials)) {
	t.Helper()
	auth, valid := factory(t)
	if contract.IsNil(auth) {
		t.Fatal("nil authenticator")
	}
	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()

	t.Run("fail_closed", func(t *testing.T) {
		cases := []struct {
			name  string
			creds contract.Credentials
		}{
			{name: "empty", creds: contract.Credentials{}},
			{name: "tampered_token", creds: contract.Credentials{Scheme: valid.Scheme, Token: valid.Token + ".tampered"}},
			{name: "unknown_scheme", creds: contract.Credentials{Scheme: "spitest-invalid", Token: "bad"}},
		}
		for _, tc := range cases {
			p, err := auth.Authenticate(ctx, tc.creds)
			if err == nil {
				t.Fatalf("%s credentials accepted: %+v", tc.name, p)
			}
			assertZeroPrincipal(t, tc.name, p)
		}
	})

	baseline, err := auth.Authenticate(ctx, cloneCredentials(valid))
	check(t, err)
	if baseline.Subject == "" {
		t.Fatal("valid credentials returned empty Subject")
	}
	orig := baseline.Clone()

	t.Run("principal_clone_isolation", func(t *testing.T) {
		mut := baseline
		mutatePrincipal(&mut)
		fresh, err := auth.Authenticate(ctx, cloneCredentials(valid))
		check(t, err)
		if !reflect.DeepEqual(fresh, orig) {
			t.Fatalf("mutating returned Principal corrupted subsequent call: got %+v, want %+v", fresh, orig)
		}
		if fresh.HasPerm("spitest:mutated") || fresh.HasRole("spitest-mutated-role") {
			t.Fatalf("mutation leaked into fresh Principal: %+v", fresh)
		}
		if _, leaked := fresh.Claims["spitest_mutated"]; leaked {
			t.Fatalf("claim mutation leaked into fresh Principal: %+v", fresh.Claims)
		}
	})

	t.Run("concurrent", func(t *testing.T) {
		const workers = 8
		start := make(chan struct{})
		var (
			wg   sync.WaitGroup
			mu   sync.Mutex
			errs []error
		)
		for range workers {
			wg.Go(func() {
				defer func() {
					if r := recover(); r != nil {
						mu.Lock()
						errs = append(errs, fmt.Errorf("auth worker panic: %v", r))
						mu.Unlock()
					}
				}()
				<-start
				p, err := auth.Authenticate(ctx, cloneCredentials(valid))
				if err != nil {
					mu.Lock()
					errs = append(errs, err)
					mu.Unlock()
					return
				}
				if !reflect.DeepEqual(p, orig) {
					mu.Lock()
					errs = append(errs, fmt.Errorf("concurrent Authenticate mismatch: got %+v, want %+v", p, orig))
					mu.Unlock()
					return
				}
				// Mutate returned copy concurrently to expose shared backing storage under -race.
				mutatePrincipal(&p)
			})
		}
		close(start)
		wg.Wait()
		for _, err := range errs {
			t.Error(err)
		}
	})

	t.Run("canceled_ctx", func(t *testing.T) {
		cctx, ccancel := context.WithCancel(ctx)
		ccancel()
		p, err := auth.Authenticate(cctx, cloneCredentials(valid))
		if err == nil {
			t.Fatalf("canceled ctx accepted: %+v", p)
		}
		assertZeroPrincipal(t, "canceled_ctx", p)
	})
}
