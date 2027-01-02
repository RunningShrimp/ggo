package etcdregistry

import (
	"context"
	"errors"
	"sync"

	"github.com/RunningShrimp/ggo/core/spi"
	clientv3 "go.etcd.io/etcd/client/v3"
)

type watcher struct {
	r          *Registry
	prefix     string
	ctx        context.Context
	cancel     context.CancelFunc
	stopMu     sync.Mutex
	lifeStop   func() bool
	ctxStop    func() bool
	detachOnce sync.Once
	mu         sync.Mutex
	initial    []spi.ServiceInstance
	rev        int64
	stream     clientv3.WatchChan
}

// Watch returns a watcher starting from an immediate consistent snapshot.
func (r *Registry) Watch(ctx context.Context, service string) (spi.Watcher, error) {
	if ctx == nil {
		return nil, errors.New("etcdregistry: nil context")
	}
	if !segment(service) {
		return nil, errors.New("etcdregistry: invalid service")
	}
	r.mu.Lock()
	if err := r.life.Err(); err != nil {
		r.mu.Unlock()
		return nil, err
	}
	r.watchWG.Add(1)
	r.mu.Unlock()

	prefix := r.prefix(service)
	initial, rev, err := r.read(ctx, prefix)
	if err != nil {
		r.watchWG.Done()
		return nil, err
	}
	child, cancel := context.WithCancel(ctx)
	w := &watcher{r: r, prefix: prefix, ctx: child, cancel: cancel, initial: initial, rev: rev}
	w.stopMu.Lock()
	w.lifeStop = context.AfterFunc(r.life, w.detach)
	w.ctxStop = context.AfterFunc(ctx, w.detach)
	w.stopMu.Unlock()
	return w, nil
}

func (w *watcher) detach() {
	w.detachOnce.Do(func() {
		w.stopMu.Lock()
		lifeStop, ctxStop := w.lifeStop, w.ctxStop
		w.stopMu.Unlock()
		if lifeStop != nil {
			lifeStop()
		}
		if ctxStop != nil {
			ctxStop()
		}
		w.cancel()
		w.mu.Lock()
		w.stream = nil
		w.mu.Unlock()
		w.r.watchWG.Done()
	})
}

// Next returns the initial snapshot, then reuses a persistent watch stream
// starting at snapshot revision + 1 and coalesces queued events before re-reading.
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
	if w.stream == nil {
		w.stream = w.r.Client().Watch(w.ctx, w.prefix, clientv3.WithPrefix(), clientv3.WithRev(w.rev+1))
	}
	for {
		select {
		case <-w.ctx.Done():
			w.stream = nil
			return nil, w.ctx.Err()
		default:
		}
		select {
		case <-w.ctx.Done():
			w.stream = nil
			return nil, w.ctx.Err()
		case event, ok := <-w.stream:
			if !ok {
				w.stream = nil
				return nil, errors.New("etcdregistry: watch closed")
			}
			if err := event.Err(); err != nil {
				w.stream = nil
				if event.CompactRevision != 0 {
					rows, rev, readErr := w.r.read(w.ctx, w.prefix)
					if readErr == nil {
						w.rev = rev
					}
					return rows, readErr
				}
				return nil, err
			}
			if evRev := event.Header.GetRevision(); evRev > 0 && evRev <= w.rev {
				continue
			}
		drain:
			for {
				select {
				case nextEv, ok := <-w.stream:
					if !ok {
						w.stream = nil
						break drain
					}
					if err := nextEv.Err(); err != nil {
						w.stream = nil
						if nextEv.CompactRevision == 0 {
							return nil, err
						}
						break drain
					}
				default:
					break drain
				}
			}
			rows, rev, err := w.r.read(w.ctx, w.prefix)
			if err == nil {
				w.rev = rev
			}
			return rows, err
		}
	}
}

// Stop cancels the watch stream and detaches lifecycle callbacks.
func (w *watcher) Stop() error {
	w.detach()
	return nil
}
