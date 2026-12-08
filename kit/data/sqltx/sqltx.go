// Package sqltx 提供事务 ctx 传递：Repository 层通过 Executor(ctx, db)
// 一行获取当前执行器（事务内返回 *sql.Tx，否则 *sql.DB），领域层零侵入
// （docs/design/02 §5.1）。
package sqltx

import (
	"context"
	"database/sql"
)

type sqlTxKey struct{}

// DBTX 是 *sql.DB 与 *sql.Tx 共同满足的执行接口。
type DBTX interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// NewContext 把事务注入 ctx（由 TxManager 调用；业务代码不要直接用）。
func NewContext(ctx context.Context, tx *sql.Tx) context.Context {
	return context.WithValue(ctx, sqlTxKey{}, tx)
}

// Executor 返回当前执行器：ctx 内有事务则返回 *sql.Tx，否则回退 db。
func Executor(ctx context.Context, db *sql.DB) DBTX {
	if tx, ok := ctx.Value(sqlTxKey{}).(*sql.Tx); ok && tx != nil {
		return tx
	}
	return db
}

// Current 返回事务本体（无事务时 nil）。
func Current(ctx context.Context) *sql.Tx {
	tx, _ := ctx.Value(sqlTxKey{}).(*sql.Tx)
	return tx
}
