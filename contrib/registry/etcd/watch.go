package etcdregistry

import (
	"context"
	"errors"
	"sync"

	"github.com/RunningShrimp/ggo/core/spi"
	clientv3 "go.etcd.io/etcd/client/v3"
)

type watcher struct {
	r       *Registry
	prefix  string
	ctx     context.Context
	cancel  context.CancelFunc
	detach  func() bool
	mu      sync.Mutex
	initial []spi.ServiceInstance
	rev     int64
}

func (r *Registry) Watch(ctx context.Context, service string) (spi.Watcher, error) {
	if !segment(service) {
		return nil, errors.New("etcdregistry: invalid service")
	}
	prefix := r.prefix(service)
	initial, rev, err := r.read(ctx, prefix)
	if err != nil {
		return nil, err
	}
	child, cancel := context.WithCancel(ctx)
	return &watcher{r: r, prefix: prefix, ctx: child, cancel: cancel, detach: context.AfterFunc(r.life, cancel), initial: initial, rev: rev}, nil
}

// Start each watch at snapshot revision + 1. Closing the stream before the
// full re-read coalesces bursts without an unbounded queue for slow readers.
func (w *watcher) Next() ([]spi.ServiceInstance, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.ctx.Err(); err != nil {
		return nil, err
	}
	if w.initial != nil {
		rows := w.initial
		w.initial = nil
		return rows, nil
	}
	ctx, cancel := context.WithCancel(w.ctx)
	defer cancel()
	changes := w.r.Client().Watch(ctx, w.prefix, clientv3.WithPrefix(), clientv3.WithRev(w.rev+1))
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case event, ok := <-changes:
		if !ok {
			return nil, errors.New("etcdregistry: watch closed")
		}
		if err := event.Err(); err != nil && event.CompactRevision == 0 {
			return nil, err
		}
	}
	cancel()
	rows, rev, err := w.r.read(w.ctx, w.prefix)
	if err == nil {
		w.rev = rev
	}
	return rows, err
}
func (w *watcher) Stop() error { w.detach(); w.cancel(); return nil }
