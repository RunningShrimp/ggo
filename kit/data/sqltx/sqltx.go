// Package sqltx 提供事务 ctx 传递：Repository 层通过 Executor(ctx, db)
// 一行获取当前执行器（同一连接池事务内返回 *sql.Tx，否则 *sql.DB），领域层零侵入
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

type transaction struct {
	db *sql.DB
	tx *sql.Tx
}

// NewContext 保留旧的单库语义。多库场景用 WithTx 明确事务所属连接池。
func NewContext(ctx context.Context, tx *sql.Tx) context.Context {
	return WithTx(ctx, nil, tx)
}

// WithTx 将事务绑定到创建它的连接池，供 TxManager 和外部适配器使用。
func WithTx(ctx context.Context, db *sql.DB, tx *sql.Tx) context.Context {
	return context.WithValue(ctx, sqlTxKey{}, transaction{db, tx})
}

// Executor 只复用本池事务。db 为 nil 时沿用当前事务，其他池的操作独立提交。
func Executor(ctx context.Context, db *sql.DB) DBTX {
	t, _ := ctx.Value(sqlTxKey{}).(transaction)
	if t.tx != nil && (db == nil || t.db == nil || t.db == db) {
		return t.tx
	}
	return db
}

// Current 返回事务本体（无事务时 nil）。
func Current(ctx context.Context) *sql.Tx {
	t, _ := ctx.Value(sqlTxKey{}).(transaction)
	return t.tx
}
