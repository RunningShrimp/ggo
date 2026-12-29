package tx

import (
	"connectrpc.com/connect"
	"context"
	"crypto/tls"
	"database/sql"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/client"
	"github.com/riverqueue/river"
	"google.golang.org/grpc"
	"net"
	"net/http"
)

type GeneratedClient interface {
	Create(context.Context, *connect.Request[string]) (*connect.Response[int], error)
	Stream(context.Context) *connect.ClientStreamForClient[string, int]
}
type OrdersClient interface {
	Get(context.Context, any, ...grpc.CallOption) (any, error)
}
type memory struct{}

func (memory) Do()           {}
func helper(c *http.Client)  { c.Get("/") }
func another(c *http.Client) { helper(c) }
func hop3(c *http.Client)    { another(c) }
func hop4(c *http.Client)    { hop3(c) }
func namedCb(ctx context.Context) error {
	http.PostForm("/", nil)
	return nil
}
func use(ctx context.Context, t spi.TxManager, db *sql.DB, c *http.Client, rt http.RoundTripper, cc *grpc.ClientConn, o *client.OutboundClient, cli GeneratedClient, gcli OrdersClient, queue *river.Client, dyn func(context.Context) error) {
	c.Get("/")
	t.WithinTx(ctx, namedCb) // want "outbound.*WithinTx"
	localCb := func(ctx context.Context) error {
		tls.Dial("tcp", "127.0.0.1:443", nil)
		return nil
	}
	t.WithinTx(ctx, localCb) // want "outbound.*WithinTx"
	t.WithinTx(ctx, dyn)     // want "cannot verify WithinTx callback"
	t.WithinTx(ctx, nil)
	t.WithinTx(ctx, func(ctx context.Context) error {
		c.Get("/")                      // want "outbound.*WithinTx"
		http.Post("/", "", nil)         // want "outbound.*WithinTx"
		http.PostForm("/", nil)         // want "outbound.*WithinTx"
		rt.RoundTrip(nil)               // want "outbound.*WithinTx"
		net.Dial("tcp", "127.0.0.1:80") // want "outbound.*WithinTx"
		cc.Invoke(ctx, "/", nil, nil)   // want "outbound.*WithinTx"
		cc.NewStream(ctx, "/")          // want "outbound.*WithinTx"
		o.RoundTrip(nil)                // want "outbound.*WithinTx"
		cli.Create(ctx, nil)            // want "outbound.*WithinTx"
		cli.Stream(ctx)                 // want "outbound.*WithinTx"
		gcli.Get(ctx, nil)              // want "outbound.*WithinTx"
		helper(c)                       // want "outbound.*WithinTx"
		// ggo:allow GGO011 controlled fixture
		c.Head("/")
		another(c) // want "outbound.*WithinTx"
		hop4(c)    // want "outbound.*WithinTx"
		db.Exec("INSERT INTO orders VALUES(1)")
		memory{}.Do()
		return queue.InsertTx(ctx, db, nil)
	})
}

func depthOrder(ctx context.Context, t spi.TxManager, c *http.Client) {
	t.WithinTx(ctx, func(ctx context.Context) error {
		hop3(c) // want "outbound.*WithinTx"
		hop4(c) // want "outbound.*WithinTx"
		return nil
	})
}

type stub struct{}

func (stub) WithinTx(context.Context, func()) {}
func localQueue(ctx context.Context) {
	stub{}.WithinTx(ctx, func() { http.Get("/") })
}
