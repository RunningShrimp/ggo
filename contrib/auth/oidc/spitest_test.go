package oidc_test

import (
	"testing"

	"github.com/RunningShrimp/ggo/contrib/auth/oidc"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

func TestVerifierSPI(t *testing.T) {
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component {
		v, err := oidc.NewVerifier(
			oidc.WithHS256Secret([]byte("0123456789abcdef0123456789abcdef")),
			oidc.WithIssuer("https://iss.example"),
			oidc.WithAudience("my-api"),
		)
		if err != nil {
			t.Fatal(err)
		}
		return v
	})
}
