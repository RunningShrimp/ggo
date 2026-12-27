package otelobs_test

import (
	"testing"

	"github.com/RunningShrimp/ggo/contrib/obs/otel"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

func TestProviderSPI(t *testing.T) {
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component {
		p, err := otelobs.NewProvider(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return p
	})
}
