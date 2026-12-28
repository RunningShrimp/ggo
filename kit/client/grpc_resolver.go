package client

import (
	"cmp"
	"context"
	"errors"
	"time"

	"github.com/RunningShrimp/ggo/core/contract"
)

type GRPCResolverTarget struct {
	Scheme, Service, Protocol string
	Filters                   []Filter
}
type GRPCResolverBuilder struct {
	sel    *Selector
	target GRPCResolverTarget
}
type ResolverOption func(*GRPCResolverBuilder) error

func WithResolverTarget(t GRPCResolverTarget) ResolverOption {
	return contract.CheckedOption(true, "client: invalid option", func(b *GRPCResolverBuilder) { b.target = t })
}
func WithResolverSelector(s *Selector) ResolverOption {
	return contract.CheckedOption(s != nil, "client: invalid option", func(b *GRPCResolverBuilder) { b.sel = s })
}
func NewGRPCResolverBuilder(opts ...ResolverOption) (*GRPCResolverBuilder, error) {
	b := new(GRPCResolverBuilder)
	if e := contract.ApplyOptions(b, opts, "client: nil option"); e != nil {
		return nil, e
	}
	if b.sel == nil {
		return nil, errors.New("client: selector required")
	}
	t := &b.target
	t.Scheme = cmp.Or(t.Scheme, "ggo")
	t.Filters = append([]Filter{FilterProtocol(cmp.Or(t.Protocol, "grpc"))}, t.Filters...)
	return b, nil
}
func (b *GRPCResolverBuilder) Scheme() string { return b.target.Scheme }
func (b *GRPCResolverBuilder) resolve(ctx context.Context, key string) ([]Node, <-chan struct{}, error) {
	return b.sel.resolve(ctx, cmp.Or(key, b.target.Service), b.target.Filters...)
}
func (b *GRPCResolverBuilder) Resolve(ctx context.Context, key string) ([]Node, error) {
	ns, _, e := b.resolve(ctx, key)
	return ns, e
}
func (b *GRPCResolverBuilder) Subscribe(ctx context.Context, key string, update func([]Node), fail func(error)) error {
	if update == nil || fail == nil {
		return errors.New("client: resolver callbacks required")
	}
	return b.sel.start(func() {
		backoff := 10 * time.Millisecond
		for {
			ns, next, e := b.resolve(ctx, key)
			if ctx.Err() != nil || b.sel.ctx.Err() != nil {
				return
			}
			var timer *time.Timer
			var tick <-chan time.Time
			if e != nil {
				fail(e)
				if next == nil {
					timer = time.NewTimer(backoff)
					tick, backoff = timer.C, min(backoff*2, time.Second)
				}
			} else {
				backoff = 10 * time.Millisecond
				update(ns)
			}
			select {
			case <-ctx.Done():
			case <-b.sel.ctx.Done():
			case <-next:
			case <-tick:
			}
			if timer != nil {
				timer.Stop()
			}
		}
	})
}
