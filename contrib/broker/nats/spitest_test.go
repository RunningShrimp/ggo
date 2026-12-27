package natsbroker

import (
	"context"
	"crypto/rand"
	"testing"
	"time"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/testkit/spitest"
)

func TestCoreNATSSPI(t *testing.T) {
	factory := func(t *testing.T) *Broker {
		b, err := New(withConn(newFakeConn()))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	spitest.TestBroker(t, func(t *testing.T) (spi.Publisher, spi.Subscriber) {
		b := factory(t)
		t.Cleanup(func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if err := b.Drain(ctx); err != nil {
				t.Error(err)
			}
		})
		// Core NATS exposes no delivery acknowledgements. Test those with JetStream.
		return b, struct{ spi.Subscriber }{b}
	})
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component { return factory(t) })
}

func TestJetStreamSPI(t *testing.T) {
	spitest.TestBroker(t, func(t *testing.T) (spi.Publisher, spi.Subscriber) {
		b := integrationJetStream(t, "SPI_"+rand.Text(), "ggo.spitest", "ggo.spitest.delivery")
		return b, b
	})
}
