// Package sqltx propagates SQL transactions via context keyed by connection pool.
package sqltx

import (
	"context"
	"database/sql"
)

type key struct{}
type entry struct {
	db *sql.DB
	tx *sql.Tx
}

// DBTX is satisfied by *sql.DB and *sql.Tx (sqlc compatible).
type DBTX interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	PrepareContext(context.Context, string) (*sql.Stmt, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func WithTx(ctx context.Context, db *sql.DB, tx *sql.Tx) context.Context {
	return context.WithValue(ctx, key{}, entry{db, tx})
}
func Executor(ctx context.Context, db *sql.DB) DBTX {
	if e, _ := ctx.Value(key{}).(entry); e.tx != nil && (db == nil || e.db == nil || e.db == db) {
		return e.tx
	}
	return db
}
func Current(ctx context.Context) *sql.Tx {
	e, _ := ctx.Value(key{}).(entry)
	return e.tx
}
