package grpctransport

import (
	"testing"

	"github.com/RunningShrimp/ggo/core/host"
	"github.com/RunningShrimp/ggo/testkit/spitest"
	"google.golang.org/grpc/test/bufconn"
)

func TestTransportSPI(t *testing.T) {
	spitest.TestComponentLifecycle(t, func(t *testing.T) host.Component {
		ln := bufconn.Listen(1024)
		t.Cleanup(func() { _ = ln.Close() })
		tr, err := New(WithListener(ln))
		if err != nil {
			t.Fatal(err)
		}
		return tr
	})
}
