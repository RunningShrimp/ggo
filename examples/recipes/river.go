package recipes

import (
	"context"
	"errors"
	"time"

	pgxdata "github.com/RunningShrimp/ggo/contrib/data/pgx"
	"github.com/RunningShrimp/ggo/core/host"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
)

type sendReceiptArgs struct {
	OrderID     string `json:"order_id"`
	Tenant      string `json:"tenant"`
	TraceParent string `json:"traceparent"`
}

func (sendReceiptArgs) Kind() string { return "send_receipt" }

func placeOrder(ctx context.Context, m *pgxdata.Manager, c *river.Client[pgx.Tx], id string) error {
	in, err := envelope(ctx)
	if err != nil {
		return err
	}
	if !validID(id) {
		return errors.New("invalid order ID")
	}
	return m.WithinTx(ctx, func(txCtx context.Context) error {
		return insertReceipt(txCtx, m, c, sendReceiptArgs{OrderID: id, Tenant: in.Tenant, TraceParent: in.TraceParent})
	})
}

func insertReceipt(ctx context.Context, m *pgxdata.Manager, c *river.Client[pgx.Tx], args sendReceiptArgs) error {
	tx, ok, err := m.TxFromContext(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("active pgx transaction required")
	}
	if _, err := tx.Exec(ctx, "INSERT INTO orders(tenant,id) VALUES($1,$2)", args.Tenant, args.OrderID); err != nil {
		return err
	}
	_, err = c.InsertTx(ctx, tx, args, nil)
	return err
}

func riverTransport(client *river.Client[pgx.Tx]) (*host.WorkerTransport, error) {
	run := func(ctx context.Context, stop <-chan struct{}) error {
		if err := client.Start(ctx); err != nil {
			return err
		}
		select {
		case <-stop:
		case <-ctx.Done():
		case <-client.Stopped():
			if ctx.Err() == nil {
				return errors.New("river stopped unexpectedly")
			}
			return nil
		}
		drain, cancel := context.WithTimeout(context.WithoutCancel(ctx), 14*time.Second)
		defer cancel()
		return client.Stop(drain)
	}
	return host.NewWorkerTransport(
		host.WithWorkerName("river"),
		host.WithWorkerRun(run),
		host.WithDrainTimeout(15*time.Second),
	)
}
