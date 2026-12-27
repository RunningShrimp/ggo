package nacosconfig

import (
	"testing"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

func TestSourceSPI(t *testing.T) {
	newSource := func(t *testing.T) *Source {
		src, err := New(WithDataID("app.json"), WithClient(&fakeConfigClient{content: `{"version":1,"maxItems":3}`}))
		if err != nil {
			t.Fatal(err)
		}
		return src
	}
	spitest.TestConfigSource(t, func(t *testing.T) spi.ConfigSource { return newSource(t) })
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component { return newSource(t) })
}
