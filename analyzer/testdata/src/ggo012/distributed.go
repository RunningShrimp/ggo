package dual

import (
	"context"
	"database/sql"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/riverqueue/river"
)

type OrderRepo interface{ Save() error }
type Other struct{}

func (Other) Publish(string) {}
func write(ctx context.Context, db *sql.DB, p spi.Publisher) {
	const sqlInsert = "insert into orders values (1)"
	db.ExecContext(ctx, sqlInsert)
	p.Publish(ctx, spi.Message{}) // want "dual-write"
}
func tx(ctx context.Context, db *sql.DB, p spi.Publisher, tm spi.TxManager) {
	tm.WithinTx(ctx, func(ctx context.Context) error {
		db.QueryRowContext(ctx, "DELETE FROM orders RETURNING id")
		return nil
	})
	p.Publish(ctx, spi.Message{}) // want "dual-write"
}
func repo(ctx context.Context, r OrderRepo, p spi.Publisher) { r.Save(); p.Publish(ctx, spi.Message{}) } // want "dual-write"
func read(ctx context.Context, db *sql.DB, p spi.Publisher, q *river.Client) {
	db.QueryRowContext(ctx, "SELECT id FROM orders FOR UPDATE")
	q.InsertTx(ctx, db, nil)
	p.Publish(ctx, spi.Message{})
}
func other(ctx context.Context, db *sql.DB) {
	db.Exec("UPDATE orders SET x=1")
	Other{}.Publish("hi")
}
func exempt(ctx context.Context, db *sql.DB, p spi.Publisher) {
	db.Exec("DELETE FROM orders")
	p.Publish(ctx, spi.Message{}) // ggo:allow GGO012 intentional migration
}

func readWithArg(ctx context.Context, db *sql.DB, p spi.Publisher) {
	db.QueryRowContext(ctx, "SELECT id FROM orders WHERE action=?", "DELETE")
	p.Publish(ctx, spi.Message{})
}

func separateClosures(ctx context.Context, db *sql.DB, p spi.Publisher) {
	routeA := func() { db.Exec("INSERT INTO orders VALUES (1)") }
	routeB := func() { p.Publish(ctx, spi.Message{}) }
	routeA()
	routeB()
}
