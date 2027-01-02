package grpctransport

import (
	"context"
	"errors"
	"net/url"

	"github.com/RunningShrimp/ggo/kit/client"
	"google.golang.org/grpc/attributes"
	"google.golang.org/grpc/resolver"
)

type resolverBuilder struct{ *client.GRPCResolverBuilder }
type subscription struct{ cancel context.CancelFunc }

// NewResolverBuilder wraps a client.GRPCResolverBuilder as a gRPC resolver.Builder.
func NewResolverBuilder(b *client.GRPCResolverBuilder) resolver.Builder { return resolverBuilder{b} }

// Build creates a gRPC resolver backed by the wrapped client.GRPCResolverBuilder.
func (r resolverBuilder) Build(
	t resolver.Target, cc resolver.ClientConn, _ resolver.BuildOptions,
) (resolver.Resolver, error) {
	if r.GRPCResolverBuilder == nil {
		return nil, errors.New("grpc: resolver builder must not be nil")
	}
	ctx, stop := context.WithCancel(context.Background())
	fail := func(e error) {
		if ctx.Err() != nil {
			return
		}
		// Keep last-known-good addresses on transient discovery errors.
		cc.ReportError(e)
	}
	err := r.Subscribe(ctx, t.Endpoint(), func(nodes []client.Node) {
		if ctx.Err() != nil {
			return
		}
		var state resolver.State
		for _, n := range nodes {
			u, e := url.Parse(n.Endpoint)
			if e != nil || u.Host == "" {
				continue
			}
			var attrs *attributes.Attributes
			for k, v := range n.Metadata {
				attrs = attrs.WithValue(k, v)
			}
			state.Addresses = append(state.Addresses, resolver.Address{Addr: u.Host, Attributes: attrs})
		}
		if len(nodes) > 0 && len(state.Addresses) == 0 {
			cc.ReportError(errors.New("grpc: no valid discovery endpoints"))
			return
		}
		if e := cc.UpdateState(state); e != nil {
			cc.ReportError(e)
		}
	}, fail)
	if err != nil {
		stop()
		return nil, err
	}
	return subscription{stop}, nil
}

// ResolveNow is a no-op because discovery updates are pushed via Subscribe.
func (subscription) ResolveNow(resolver.ResolveNowOptions) {}

// Close cancels the underlying discovery subscription.
func (s subscription) Close() { s.cancel() }
