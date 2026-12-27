package tx

import (
	"connectrpc.com/connect"
	"context"
	"database/sql"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/client"
	"github.com/riverqueue/river"
	"google.golang.org/grpc"
	"net/http"
)

type GeneratedClient interface {
	Create(context.Context, *connect.Request[string]) (*connect.Response[int], error)
}
type memory struct{}

func (memory) Do()           {}
func helper(c *http.Client)  { c.Get("/") }
func another(c *http.Client) { helper(c) }
func use(ctx context.Context, t spi.TxManager, db *sql.DB, c *http.Client, cc *grpc.ClientConn, o *client.OutboundClient, client GeneratedClient, queue *river.Client) {
	c.Get("/")
	t.WithinTx(ctx, func(ctx context.Context) error {
		c.Get("/")                    // want "outbound.*WithinTx"
		http.Post("/", "", nil)       // want "outbound.*WithinTx"
		cc.Invoke(ctx, "/", nil, nil) // want "outbound.*WithinTx"
		cc.NewStream(ctx, "/")        // want "outbound.*WithinTx"
		o.RoundTrip(nil)              // want "outbound.*WithinTx"
		client.Create(ctx, nil)       // want "outbound.*WithinTx"
		helper(c)                     // want "outbound.*WithinTx"
		// ggo:allow GGO011 controlled fixture
		c.Head("/")
		another(c)
		db.Exec("INSERT INTO orders VALUES(1)")
		memory{}.Do()
		return queue.InsertTx(ctx, db, nil)
	})
}

type stub struct{}

func (stub) WithinTx(context.Context, func()) {}
func localQueue(ctx context.Context) {
	stub{}.WithinTx(ctx, func() { http.Get("/") })
}
