package managed

import (
	"context"
	"github.com/RunningShrimp/ggo/core/host"
)

type worker struct{}

var _ host.Transport = worker{}

func (worker) Serve(context.Context) error { return nil }
func (worker) Drain(ctx context.Context) error {
	done := make(chan struct{})
	go func() { close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
