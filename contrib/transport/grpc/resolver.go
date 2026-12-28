package grpctransport

import (
	"context"
	"errors"
	"github.com/RunningShrimp/ggo/kit/client"
	"google.golang.org/grpc/attributes"
	"google.golang.org/grpc/resolver"
	"net/url"
)

type resolverBuilder struct{ *client.GRPCResolverBuilder }
type subscription struct{ cancel context.CancelFunc }

func NewResolverBuilder(b *client.GRPCResolverBuilder) resolver.Builder { return resolverBuilder{b} }
func (r resolverBuilder) Build(t resolver.Target, cc resolver.ClientConn, _ resolver.BuildOptions) (resolver.Resolver, error) {
	if r.GRPCResolverBuilder == nil {
		return nil, errors.New("grpc: resolver builder must not be nil")
	}
	ctx, stop := context.WithCancel(context.Background())
	fail := func(e error) {
		if ctx.Err() != nil {
			return
		}
		// Clear stale endpoints when discovery no longer has eligible nodes.
		if err := cc.UpdateState(resolver.State{}); err != nil {
			e = errors.Join(e, err)
		}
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
				fail(errors.New("grpc: invalid discovery endpoint"))
				return
			}
			var attrs *attributes.Attributes
			for k, v := range n.Metadata {
				attrs = attrs.WithValue(k, v)
			}
			state.Addresses = append(state.Addresses, resolver.Address{Addr: u.Host, Attributes: attrs})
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
func (subscription) ResolveNow(resolver.ResolveNowOptions) {}
func (s subscription) Close()                              { s.cancel() }
