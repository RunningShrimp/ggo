package client

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
)

const (
	resolverInitialBackoff = 10 * time.Millisecond
	resolverMaxBackoff     = time.Second
	resolverStableWindow   = time.Second
	resolverRapidWindow    = 50 * time.Millisecond
	resolverMaxRapidLoops  = 2
)

// GRPCResolverTarget configures scheme, default service, protocol, and filters for gRPC resolution.
type GRPCResolverTarget struct {
	Scheme   string
	Service  string
	Protocol string
	Filters  []Filter
}

// GRPCResolverBuilder resolves and watches service nodes backed by a Selector.
type GRPCResolverBuilder struct {
	sel    *Selector
	target GRPCResolverTarget
}

// ResolverOption configures a GRPCResolverBuilder.
type ResolverOption func(*GRPCResolverBuilder) error

// WithResolverTarget sets the default target metadata and filters for a GRPCResolverBuilder.
func WithResolverTarget(t GRPCResolverTarget) ResolverOption {
	return contract.CheckedOption(
		!slices.ContainsFunc(t.Filters, func(f Filter) bool { return contract.IsNil(f) }),
		"client: invalid option",
		func(b *GRPCResolverBuilder) {
			t.Filters = slices.Clone(t.Filters)
			b.target = t
		},
	)
}

// WithResolverSelector configures the backing Selector for a GRPCResolverBuilder.
func WithResolverSelector(s *Selector) ResolverOption {
	return contract.CheckedOption(s != nil, "client: invalid option", func(b *GRPCResolverBuilder) {
		b.sel = s
	})
}

// NewGRPCResolverBuilder constructs a validated GRPCResolverBuilder.
func NewGRPCResolverBuilder(opts ...ResolverOption) (*GRPCResolverBuilder, error) {
	b := new(GRPCResolverBuilder)
	if err := contract.ApplyOptions(b, opts, "client: nil option"); err != nil {
		return nil, err
	}
	if b.sel == nil {
		return nil, errors.New("client: selector required")
	}
	t := &b.target
	t.Scheme = cmp.Or(t.Scheme, "ggo")
	t.Filters = append([]Filter{FilterProtocol(cmp.Or(t.Protocol, "grpc"))}, t.Filters...)
	return b, nil
}

// Scheme returns the resolver URI scheme.
func (b *GRPCResolverBuilder) Scheme() string { return b.target.Scheme }

func (b *GRPCResolverBuilder) resolveSnap(ctx context.Context, key string) ([]Node, *snapshot, error) {
	return b.sel.resolveSnap(ctx, cmp.Or(key, b.target.Service), b.target.Filters...)
}

// Resolve returns the current matching nodes for key.
func (b *GRPCResolverBuilder) Resolve(ctx context.Context, key string) ([]Node, error) {
	ns, _, err := b.resolveSnap(ctx, key)
	return ns, err
}

// Subscribe watches key and invokes update on resolved snapshots or fail on errors.
// Rapid watch closures without snapshot progress are backed off exponentially to prevent spin loops.
func (b *GRPCResolverBuilder) Subscribe(ctx context.Context, key string, update func([]Node), fail func(error)) error {
	if ctx == nil {
		return errors.New("client: context required")
	}
	if update == nil || fail == nil {
		return errors.New("client: resolver callbacks required")
	}
	targetKey := cmp.Or(key, b.target.Service)
	return b.sel.start(func() {
		defer func() {
			if r := recover(); r != nil {
				logger := b.sel.logger
				if logger == nil {
					logger = slog.Default()
				}
				logger.ErrorContext(ctx, "client: resolver panic", "panic", r)
			}
		}()
		unpin := b.sel.pin(targetKey)
		defer unpin()
		backoff := resolverInitialBackoff
		rapidLoops := 0
		for {
			started := time.Now()
			ns, snap, err := b.resolveSnap(ctx, targetKey)
			if ctx.Err() != nil || b.sel.ctx.Err() != nil {
				return
			}
			var next <-chan struct{}
			var wait time.Duration
			if err != nil {
				fail(err)
				rapidLoops = 0
				if snap == nil {
					wait = backoff
					backoff = min(backoff*2, resolverMaxBackoff)
				}
			} else {
				update(ns)
			}
			if snap != nil {
				next = snap.changed
			}
			if wait == 0 {
				select {
				case <-ctx.Done():
					return
				case <-b.sel.ctx.Done():
					return
				case <-next:
				}
				if ctx.Err() != nil || b.sel.ctx.Err() != nil {
					return
				}
				elapsed := time.Since(started)
				if snap.failed.Load() {
					wait = backoff
					backoff = min(backoff*2, resolverMaxBackoff)
					rapidLoops = 0
				} else if elapsed >= resolverStableWindow {
					backoff = resolverInitialBackoff
					rapidLoops = 0
				} else if elapsed < resolverRapidWindow {
					rapidLoops++
					if rapidLoops > resolverMaxRapidLoops {
						wait = backoff
						backoff = min(backoff*2, resolverMaxBackoff)
					}
				} else {
					rapidLoops = 0
				}
			}
			if wait > 0 {
				timer := time.NewTimer(wait)
				select {
				case <-ctx.Done():
					timer.Stop()
					return
				case <-b.sel.ctx.Done():
					timer.Stop()
					return
				case <-timer.C:
				}
			}
		}
	})
}
