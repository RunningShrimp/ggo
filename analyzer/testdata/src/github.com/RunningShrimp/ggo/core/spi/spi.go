package spi

import "context"

type TxOption func() error
type TxManager interface {
	WithinTx(context.Context, func(context.Context) error, ...TxOption) error
}
