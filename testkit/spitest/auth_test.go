package spitest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/RunningShrimp/ggo/core/contract"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

type memAuth struct {
	token string
	user  contract.Principal
}

func (a memAuth) Authenticate(ctx context.Context, c contract.Credentials) (contract.Principal, error) {
	if err := ctx.Err(); err != nil {
		return contract.Principal{}, err
	}
	if c.Scheme != "bearer" || c.Token != a.token {
		return contract.Principal{}, errors.New("invalid credentials")
	}
	return a.user.Clone(), nil
}

func TestAuthenticatorContract(t *testing.T) {
	spitest.TestAuthenticator(t, func(*testing.T) (contract.Authenticator, contract.Credentials) {
		a := memAuth{
			token: "valid-token",
			user: contract.Principal{
				Subject: "alice",
				Tenant:  "acme",
				Roles:   []string{"admin"},
				Perms:   map[string]struct{}{"orders:read": {}},
				Claims: map[string]any{
					"tier":   "gold",
					"nested": map[string]any{"zone": "east"},
					"tags":   []string{"a", "b"},
				},
			},
		}
		return a, contract.Credentials{Scheme: "bearer", Token: "valid-token"}
	})
}
