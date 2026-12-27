package store

import (
	"context"
	"database/sql"
	"github.com/RunningShrimp/ggo/core/spi"
	"github.com/RunningShrimp/ggo/kit/outbox"
)

func enqueue(ctx context.Context, db *sql.DB, p spi.Publisher, q outbox.Store) {
	db.Exec("UPDATE orders SET x=1")
	q.Enqueue(ctx, outbox.Record{})
	p.Publish(ctx, spi.Message{})
}

type other struct{}

func (other) Enqueue() {}
func nonStore(ctx context.Context, db *sql.DB, p spi.Publisher) {
	db.Exec("UPDATE orders SET x=1")
	other{}.Enqueue()
	p.Publish(ctx, spi.Message{}) // want "dual-write"
}
