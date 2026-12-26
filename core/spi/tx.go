package spi

import (
	"context"
	"database/sql"
	"errors"
)

// TxOption configures transaction behavior passed to TxManager.WithinTx.
type TxOption func(*TxOptions) error

// TxOptions captures resolved transaction options.
type TxOptions struct {
	Isolation sql.IsolationLevel
	ReadOnly  bool
	Savepoint bool
}

// WithIsolation sets the SQL transaction isolation level.
func WithIsolation(level sql.IsolationLevel) TxOption {
	return func(o *TxOptions) error {
		if o == nil {
			return errors.New("spi: nil TxOptions")
		}
		if level < sql.LevelDefault || level > sql.LevelLinearizable {
			return errors.New("spi: invalid sql isolation level")
		}
		o.Isolation = level
		return nil
	}
}

// WithReadOnly marks the transaction read-only when true.
func WithReadOnly(readOnly bool) TxOption {
	return func(o *TxOptions) error {
		if o == nil {
			return errors.New("spi: nil TxOptions")
		}
		o.ReadOnly = readOnly
		return nil
	}
}

// WithSavepoint enables nested savepoint handling when true.
func WithSavepoint(savepoint bool) TxOption {
	return func(o *TxOptions) error {
		if o == nil {
			return errors.New("spi: nil TxOptions")
		}
		o.Savepoint = savepoint
		return nil
	}
}

// TxManager executes fn inside a transaction boundary.
type TxManager interface {
	WithinTx(ctx context.Context, fn func(ctx context.Context) error, opts ...TxOption) error
}
