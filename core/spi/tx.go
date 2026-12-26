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

func txOpt(fn func(*TxOptions) error) TxOption {
	return func(o *TxOptions) error {
		if o == nil {
			return errors.New("spi: nil TxOptions")
		}
		return fn(o)
	}
}

func WithIsolation(level sql.IsolationLevel) TxOption {
	return txOpt(func(o *TxOptions) error {
		if level < sql.LevelDefault || level > sql.LevelLinearizable {
			return errors.New("spi: invalid sql isolation level")
		}
		o.Isolation = level
		return nil
	})
}

func WithReadOnly(ro bool) TxOption {
	return txOpt(func(o *TxOptions) error { o.ReadOnly = ro; return nil })
}

func WithSavepoint(sp bool) TxOption {
	return txOpt(func(o *TxOptions) error { o.Savepoint = sp; return nil })
}

// TxManager executes fn inside a transaction boundary.
type TxManager interface {
	WithinTx(ctx context.Context, fn func(ctx context.Context) error, opts ...TxOption) error
}
