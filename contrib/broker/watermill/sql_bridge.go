package watermillbroker

import (
	"context"
	"database/sql"
	"errors"

	"github.com/RunningShrimp/ggo/core/contract"
	wsql "github.com/ThreeDotsLabs/watermill-sql/v4/pkg/sql"
	"github.com/ThreeDotsLabs/watermill/message"
)

// SQLExecutor is implemented by both *sql.DB and *sql.Tx.
type SQLExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}
type sqlBridge struct{ db SQLExecutor }
type SQLBridgeOption func(*sqlBridge) error

func WithSQLExecutor(db SQLExecutor) SQLBridgeOption {
	return func(c *sqlBridge) error {
		if contract.IsNil(db) {
			return errors.New("watermill: nil SQL executor")
		}
		c.db = db
		return nil
	}
}

// NewSQLOutboxBridge targets pre-provisioned Watermill PostgreSQL tables.
// The caller retains ownership of the SQL connection and transaction boundary.
func NewSQLOutboxBridge(opts ...SQLBridgeOption) (message.Publisher, error) {
	var c sqlBridge
	for _, opt := range opts {
		if opt == nil {
			return nil, errors.New("watermill: nil SQL bridge option")
		}
		if err := opt(&c); err != nil {
			return nil, err
		}
	}
	if c.db == nil {
		return nil, errors.New("watermill: SQL executor required")
	}
	return wsql.NewPublisher(c, wsql.PublisherConfig{SchemaAdapter: wsql.DefaultPostgreSQLSchema{}}, nil)
}

func (c sqlBridge) ExecContext(ctx context.Context, q string, args ...any) (wsql.Result, error) {
	return c.db.ExecContext(ctx, q, args...)
}
func (c sqlBridge) QueryContext(ctx context.Context, q string, args ...any) (wsql.Rows, error) {
	return c.db.QueryContext(ctx, q, args...)
}
