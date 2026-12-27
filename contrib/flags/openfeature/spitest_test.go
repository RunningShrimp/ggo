package openfeatureflags_test

import (
	"testing"

	openfeatureflags "github.com/RunningShrimp/ggo/contrib/flags/openfeature"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/testkit/spitest"
	"github.com/open-feature/go-sdk/openfeature"
)

func TestEvaluatorSPI(t *testing.T) {
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component {
		e, err := openfeatureflags.New(openfeatureflags.WithProvider(openfeature.NoopProvider{}))
		if err != nil {
			t.Fatal(err)
		}
		return e
	})
}
